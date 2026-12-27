#!/bin/bash
set -eu
here="$(cd "$(dirname "$0")" && pwd)"
destination="${1:?Pass a destination .app path}"
platform="${2:?Pass the compiled cmd/agentflow platform executable}"
mysql="${3:?Pass the MySQL 8.4 distribution directory}"
# Build signed executables at fresh inodes. Overwriting an executable that
# macOS has already launched can leave its old code-signing pages cached.
mkdir -p "$(dirname "$destination")"
stage="$(mktemp -d "$(dirname "$destination")/.meldloop-build.XXXXXXXX")"
trap 'rm -rf "$stage"' EXIT
app="$stage/$(basename "$destination")"
res="$app/Contents/Resources"
mkdir -p "$app/Contents/MacOS" "$res/mysql/bin" "$res/mysql/lib" "$res/seed"
cp "$here/Info.plist" "$app/Contents/Info.plist"
cp "$platform" "$res/platform"
cp "$here/local_workspace.py" "$here/report_access.py" "$res/"
if [[ "${4:-}" == "--enterprise-demo" || "${4:-}" == "--conversation-demo" ]]; then
  /usr/libexec/PlistBuddy -c "Add :MeldLoopEnterpriseDemo bool true" "$app/Contents/Info.plist"
  /usr/libexec/PlistBuddy -c "Set :CFBundleIdentifier dev.meldloop.enterprise-demo" "$app/Contents/Info.plist"
  if [[ "$4" == "--conversation-demo" ]]; then
    cp "$here/booking_tour.py" "$res/"
    /usr/libexec/PlistBuddy -c "Add :MeldLoopConversationDemo bool true" "$app/Contents/Info.plist"
    /usr/libexec/PlistBuddy -c "Set :CFBundleIdentifier dev.meldloop.conversation-demo" "$app/Contents/Info.plist"
  fi
  member="${5:?Pass the compiled cmd/loopforge-pm service for the full desktop demo}"
  cp "$member" "$res/member"
  cp "$here/member_sample.py" "$res/"
  if [[ -n "${MELDLOOP_HOSTED_DELIVERY_FILE:-}" ]]; then
    cp "$MELDLOOP_HOSTED_DELIVERY_FILE" "$res/hosted-delivery.json"
  fi
  cp -R "$here/samples/fixed-booking" "$res/"
  chmod -R a+rX "$res/fixed-booking"
  mkdir -p "$res/member-migrations"
  cp "$here/../../migrations/039_project_access_events.sql" "$here/../../migrations/040_pm_task_participations.sql" "$here/../../migrations/042_pm_grant_terms.sql" "$res/member-migrations/"
  cp "$here"/../../migrations/{029,030,031,032,033,034}_pm_*.sql "$res/member-migrations/"
  cp "$here/samples/enterprise.sql" "$here/samples/coordination-usage.sql" "$here/../../migrations/031_pm_coordination_checks.sql" "$res/"
fi
cp "$here/../../migrations/001_run_obs_generated_columns.sql" "$res/"
cp "$here"/../../migrations/seed/*.sql "$res/seed/"
cp "$mysql/bin/mysql" "$mysql/bin/mysqld" "$mysql/bin/libprotobuf-lite.24.4.0.dylib" "$res/mysql/bin/"
cp "$mysql/lib/libssl.3.dylib" "$mysql/lib/libcrypto.3.dylib" "$res/mysql/lib/"
cp "$mysql/LICENSE" "$mysql/README" "$res/mysql/"
cp -R "$mysql/share/." "$res/mysql/share"
mkdir -p "$res/Notices"
cp "$here/../../LICENSE" "$here/../../THIRD_PARTY_NOTICES.md" "$here/../../web/app/harness-ui-LICENSE.txt" "$here/../../chatbot/src/assets/provider-logos/LICENSE.grasp" "$res/Notices/"
iconset="$stage/MeldLoop.iconset"
mkdir -p "$iconset"
for size in 16 32 128 256 512; do
  for scale in 1 2; do
    suffix=""
    if [ "$scale" -eq 2 ]; then suffix="@2x"; fi
    /usr/bin/sips -z "$((size*scale))" "$((size*scale))" "$here/../../web/images/meldloop-icon.png" --out "$iconset/icon_${size}x${size}${suffix}.png" >/dev/null
  done
done
/usr/bin/iconutil -c icns "$iconset" -o "$res/MeldLoop.icns"
/usr/bin/xcrun swiftc -O -swift-version 5 -target "$(uname -m)-apple-macos13.0" "$here/main.swift" "$here/PlatformWorkspace.swift" -o "$app/Contents/MacOS/MeldLoop"
/usr/bin/codesign --force --sign - "$app"
/usr/bin/codesign --verify --deep --strict "$app"
/usr/bin/python3 - "$app" "$destination" <<'PYTHON'
import ctypes
import os
from pathlib import Path
import plistlib
import sys

candidate, destination = map(Path, sys.argv[1:])
if os.path.lexists(destination):
    def bundle_id(path):
        with (path / "Contents/Info.plist").open("rb") as stream:
            return plistlib.load(stream)["CFBundleIdentifier"]

    if destination.is_symlink() or bundle_id(destination) != bundle_id(candidate):
        raise SystemExit("Destination belongs to a different application")
    # Atomically publish the new bundle without a gap for concurrent readers.
    swap = ctypes.CDLL(None, use_errno=True).renamex_np
    swap.argtypes = (ctypes.c_char_p, ctypes.c_char_p, ctypes.c_uint)
    if swap(os.fsencode(candidate), os.fsencode(destination), 2) != 0:  # RENAME_SWAP
        err = ctypes.get_errno()
        raise OSError(err, os.strerror(err))
else:
    candidate.rename(destination)
PYTHON
