"""Publish verified build outputs to the PM review registry from the trusted build worker.

Use prepare before running checks, then seal the same files with that stack ID.
The PM process only needs read access to the registry. No HTTP request can write it.
"""
import argparse
import hashlib
import json
import os
import re
import subprocess
import tempfile
from pathlib import Path

COMPONENTS = ("web", "api", "environment", "migration", "seed")
LIMIT = 8 << 20

def serialize(value):
    return json.dumps(value, separators=(",", ":"), ensure_ascii=False).replace("<","\\u003c").replace(">","\\u003e").replace("&","\\u0026").encode()

def digest(data):
    return hashlib.sha256(data).hexdigest()

def publish(root, folder, data):
    if not data or len(data)>LIMIT:
        raise ValueError("missing or oversized review artifact")
    dest = root/folder/digest(data)
    dest.parent.mkdir(parents=True,exist_ok=True)
    with tempfile.NamedTemporaryFile(dir=dest.parent,delete=False) as temp:
        name = temp.name
        temp.write(data)
        temp.flush()
        os.fsync(temp.fileno())
    try:
        try:
            os.link(name,dest)
        except FileExistsError:
            if dest.read_bytes()!=data:
                raise ValueError("registered blob changed")
    finally:
        os.unlink(name)
    return dest.name

def components(root, info):
    files = {k:publish(root,"blobs",Path(info["files"][k]).read_bytes()) for k in sorted(COMPONENTS)}
    return dict(project=info["project"],decision=info["decision"],revision=info["revision"],
                repository=info["repository"],main_commit=info["main_commit"],task_commits=dict(sorted(info["task_commits"].items())),
                rule_refs=sorted(info["rule_refs"]),instance=info["instance"],files=files)

def seal(root, info, result):
    data=components(root,info)
    stack=digest(serialize(data))
    if stack!=result["stack"]:
        raise ValueError("build inputs changed during validation")
    checks=[]
    for record in result["checks"]:
        if record["stack"]!=stack:
            raise ValueError("check belongs to a different stack")
        checks.append(dict(name=record["name"],stack=stack,state=record["state"],
                           log=publish(root,"blobs",Path(record["log"]).read_bytes())))
    page=Path(result["page"]).read_bytes()
    response=Path(result["response"]).read_bytes()
    json.loads(response)
    manifest=dict(components=data,checks=checks,page_snapshot=publish(root,"blobs",page),
                  api_response=publish(root,"blobs",response))
    return publish(root,"manifests",serialize(manifest))

def offer_local(root, info, result):
    """Publish a discoverable pending review for this specific registered worktree."""
    tree = Path(info["worktree"]).resolve(strict=True)
    def git(*args):
        return subprocess.check_output(["git", "-C", str(tree), *args], text=True).strip()
    identity = digest((info["project"] + "\0" + str(tree)).encode())[:48]
    if Path(git("rev-parse", "--show-toplevel")).resolve() != tree or info["repository"] != "local-" + identity:
        raise ValueError("Review repository and worktree differ")
    branch = "refs/heads/" + info["branch"]
    git("check-ref-format", branch)
    main = info["main_commit"]
    commits = info["task_commits"]
    if len(commits) != 2 or not all(re.fullmatch(r"[0-9a-f]{40}", c) for c in [main, *commits.values()]):
        raise ValueError("Expected two task commits and a full main commit")
    git("merge-base", "--is-ancestor", main, branch)
    for commit in commits.values():
        git("merge-base", "--is-ancestor", commit, main)
    expected = {"fullstack", *("task/" + task for task in commits)}
    if len(result["checks"]) != len(expected) or {r["name"] for r in result["checks"] if r["state"]=="passed"} != expected:
        raise ValueError("Both task tests and the combined build must pass")
    bundle = seal(root, info, result)
    folder = root / "pending"
    folder.mkdir(parents=True, exist_ok=True)
    pointer = folder / digest((info["project"]+"\n"+info["decision"]).encode())
    with tempfile.NamedTemporaryFile(mode="w", dir=folder, delete=False) as f:
        f.write(bundle+"\n")
        f.flush()
        os.fsync(f.fileno())
    os.replace(f.name, pointer)
    return bundle

def verify_environment(folder, actual_environment):
    if digest((folder/"environment").read_bytes()) != digest(actual_environment):
        raise ValueError("runtime differs from the archived environment")

def restore(root, bundle, target):
    if len(bundle)!=64 or any(c not in "0123456789abcdef" for c in bundle):
        raise ValueError("invalid bundle ID")
    def verified(folder, ref):
        if len(ref)!=64 or any(c not in "0123456789abcdef" for c in ref):raise ValueError("invalid object ID")
        raw=(root/folder/ref).read_bytes()
        if digest(raw)!=ref:raise ValueError("review object changed")
        return raw
    manifest=json.loads(verified("manifests",bundle))
    parts=manifest["components"]["files"]
    blobs={k:verified("blobs",parts[k]) for k in COMPONENTS}
    target.mkdir(parents=True,exist_ok=False)
    for k,data in blobs.items():(target/k).write_bytes(data)
    return manifest["components"]

if __name__=="__main__":
    parser=argparse.ArgumentParser(description=__doc__)
    parser.add_argument("action",choices=["prepare","seal","restore"])
    parser.add_argument("registry",type=Path)
    parser.add_argument("input",help="Build descriptor for prepare/seal; immutable bundle ID for restore")
    parser.add_argument("evidence",nargs="?",type=Path)
    args=parser.parse_args()
    if args.action=="restore":
        print(json.dumps(restore(args.registry,args.input,args.evidence)))
    else:
        info=json.loads(Path(args.input).read_text())
        print(digest(serialize(components(args.registry,info))) if args.action=="prepare" else
              (offer_local if args.action=="offer-local" else seal)(args.registry,info,json.loads(args.evidence.read_text())))
