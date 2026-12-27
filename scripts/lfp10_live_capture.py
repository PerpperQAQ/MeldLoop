"""Stage a point-in-time file set alongside an operator's consistent DB export.

The adapter supplies project-scoped relative roots and a single-transaction
InnoDB export command. Use a local filesystem with coherent inode metadata.
The staged tree is private and outside the source. Writers need no pause hook.
"""
import os
from pathlib import Path
import shutil
import stat
import subprocess
import tempfile
import time


class ChangedDuringCapture(RuntimeError):
    pass


def _stamp(st):
    return (st.st_dev, st.st_ino, st.st_mode, st.st_size, st.st_mtime_ns, st.st_ctime_ns)


def _walk(parent, name, relative, dest, stamps):
    st = os.stat(name, dir_fd=parent, follow_symlinks=False)
    is_dir = stat.S_ISDIR(st.st_mode)
    if not is_dir and not stat.S_ISREG(st.st_mode):
        raise ValueError(f'Unsupported checkpoint entry: {relative}')
    stamps[relative] = _stamp(st)
    flags = os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK
    fd = os.open(name, flags | (os.O_DIRECTORY if is_dir else 0), dir_fd=parent)
    try:
        if _stamp(os.fstat(fd)) != stamps[relative]:
            raise ChangedDuringCapture('Entry replaced during capture')
        if is_dir:
            if dest is not None:
                (dest / relative).mkdir(parents=True, exist_ok=True)
            for child in os.listdir(fd):
                _walk(fd, child, relative/child, dest, stamps)
        elif dest is not None:
            target = dest / relative
            target.parent.mkdir(parents=True, exist_ok=True)
            with os.fdopen(os.dup(fd), 'rb') as src, target.open('xb') as out:
                shutil.copyfileobj(src, out)
            target.chmod(st.st_mode & 0o777)
        if _stamp(os.fstat(fd)) != stamps[relative]:
            raise ChangedDuringCapture('Entry modified during capture')
    finally:
        os.close(fd)


def _scan(source, roots, dest=None):
    stamps = {}
    for root in roots:
        fd = os.open(source, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW)
        try:
            # The roots can sit beneath renamed intermediate directories. Their
            # parent entries must also refer to the same tree across the cut.
            ancestor = Path('.')
            for part in root.parts[:-1]:
                parent_stamp = _stamp(os.fstat(fd))
                if stamps.setdefault(ancestor, parent_stamp) != parent_stamp:
                    raise ChangedDuringCapture('Checkpoint ancestor changed')
                child = os.open(part, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW, dir_fd=fd)
                os.close(fd)
                fd = child
                ancestor /= part
            parent_stamp = _stamp(os.fstat(fd))
            if stamps.setdefault(ancestor, parent_stamp) != parent_stamp:
                raise ChangedDuringCapture('Checkpoint ancestor changed')
            _walk(fd, root.name, root, dest, stamps)
        except (FileNotFoundError, NotADirectoryError) as error:
            raise ChangedDuringCapture('Entry moved during capture') from error
        finally:
            os.close(fd)
    return stamps


def stage_live_snapshot(source, roots, destination, dump_command, attempts=8):
    """Publish a new private staging directory only after all checks pass."""
    source = Path(source).resolve(strict=True)
    destination = Path(destination).absolute()
    roots = tuple(Path(p) for p in roots)
    if (not roots or attempts < 1 or destination.exists() or destination.is_symlink()
            or destination.resolve().is_relative_to(source)):
        raise ValueError('Expected a fresh staging directory outside the source')
    for path in roots:
        if not path.parts or path.is_absolute() or '..' in path.parts or path.parts[0] == 'database.sql':
            raise ValueError('Unsafe checkpoint root')
    if len(set(roots)) != len(roots) or any(parent in roots for path in roots for parent in path.parents):
        raise ValueError('Overlapping checkpoint roots')
    for attempt in range(1, attempts + 1):
        try:
            with tempfile.TemporaryDirectory(dir=destination.parent) as temp:
                stage = Path(temp) / 'cut'
                stage.mkdir(mode=0o700)
                # Every initial observation precedes the transaction, and every
                # final observation follows it. A rename or write invalidates the copy.
                initial = _scan(source, roots, stage)
                start = time.time_ns()
                with (stage / 'database.sql').open('xb') as out:
                    subprocess.run(dump_command, stdout=out, check=True, timeout=120)
                end = time.time_ns()
                if not (stage / 'database.sql').stat().st_size:
                    raise ValueError('Empty database export')
                if initial != _scan(source, roots):
                    raise ChangedDuringCapture('File set changed across database snapshot')
                # Restore directory modes after writing their children.
                for path, stamp in sorted(initial.items(), key=lambda item: -len(item[0].parts)):
                    if path != Path(".") and stat.S_ISDIR(stamp[2]):
                        (stage / path).chmod(stamp[2] & 0o777)
                stage.rename(destination)
                return dict(attempts=attempt, transaction_window_ns=[start, end],
                            files=sum(stat.S_ISREG(s[2]) for s in initial.values()))
        except ChangedDuringCapture as error:
            if attempt == attempts:
                raise ChangedDuringCapture('File set remained busy; checkpoint discarded') from error
            time.sleep(min(attempt * .011, .12))
