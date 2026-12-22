#!/usr/bin/env python3
"""Reuse a GitHub Release's existing build identity and verified bytes during a rerun."""
import argparse
import hashlib
import json
from pathlib import Path
import re
import subprocess
import sys
import tempfile

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "operations"))
import release_pr


ASSET_NAME = re.compile(r"[A-Za-z0-9_][A-Za-z0-9._-]*\Z")


class ResumeError(ValueError):
    pass


def release_assets(repository, tag, gh):
    data = json.loads(subprocess.check_output(
        [gh, "release", "view", tag, "--repo", repository, "--json", "assets"], text=True, timeout=60))
    assets = data.get("assets") if isinstance(data, dict) else None
    if not isinstance(assets, list):
        raise ResumeError("GitHub returned no Release asset list")
    for item in assets:
        if (not isinstance(item, dict) or not isinstance(item.get("name"), str)
                or not ASSET_NAME.fullmatch(item["name"])
                or not isinstance(item.get("digest"), str)
                or not re.fullmatch(r"sha256:[0-9a-f]{64}", item["digest"])):
            raise ResumeError("GitHub returned an invalid Release asset entry")
    return assets


def _validate_ci_manifest(raw_bytes, commit=None):
    manifest = json.loads(raw_bytes)
    if not isinstance(manifest, dict):
        raise ResumeError("existing Release manifest is not a JSON object")
    if commit is not None and manifest.get("commit") != commit:
        raise ResumeError("existing Release manifest is for another source commit")
    build = manifest.get("build")
    if type(build) is not int or not re.fullmatch(r"[0-9]{12}", str(build)):
        raise ResumeError("existing Release manifest has no valid build number")
    return build


def download(repository, tag, item, gh):
    name = item["name"]
    with tempfile.TemporaryDirectory(prefix="release-resume-download-") as directory:
        subprocess.run([gh, "release", "download", tag, "--repo", repository,
                        "--pattern", name, "--dir", directory], check=True, timeout=300)
        data = (Path(directory) / name).read_bytes()
    if hashlib.sha256(data).hexdigest() != item["digest"].removeprefix("sha256:"):
        raise ResumeError("downloaded Release asset digest differs: " + name)
    return data


def prepare(repository, tag, commit, resume, gh, plan=None):
    assets = release_assets(repository, tag, gh)
    if any(item["name"] in {"latest.json", "SHA256SUMS"} for item in assets):
        resume.parent.mkdir(parents=True, exist_ok=True)
        resume.write_text(json.dumps({"build": 0, "has_manifest": True, "coordinated": True}) + "\n")
        resume.chmod(0o600)
        return 0, True, True
    descriptor = next((item for item in assets if item["name"] == "ci-latest.json"), None)
    if descriptor is not None:
        raw = download(repository, tag, descriptor, gh)
        build = _validate_ci_manifest(raw, commit)
        has_manifest = True
    else:
        data = json.loads(subprocess.check_output(
            [gh, "release", "view", tag, "--repo", repository, "--json", "createdAt"], text=True, timeout=60))
        if not isinstance(data, dict):
            raise ResumeError("GitHub Release metadata is not a JSON object")
        build = release_build_timestamp(data.get("createdAt"))
        has_manifest = False
    resume.parent.mkdir(parents=True, exist_ok=True)
    state = {"build": build, "has_manifest": has_manifest, "coordinated": False}
    if plan is not None:
        release_pr.standalone_plan(plan, repository, tag, commit, build, Path.cwd(), gh)
        state["plan_sha256"] = hashlib.sha256(plan.read_bytes()).hexdigest()
        if has_manifest:
            state["manifest_sha256"] = hashlib.sha256(raw).hexdigest()
    resume.write_text(json.dumps(state) + "\n")
    resume.chmod(0o600)
    return build, has_manifest, False


def release_build_timestamp(value):
    if not isinstance(value, str):
        raise ResumeError("GitHub Release has no creation timestamp")
    match = re.fullmatch(r"([0-9]{4})-([0-9]{2})-([0-9]{2})T([0-9]{2}):([0-9]{2}):[0-9]{2}Z", value)
    if match is None:
        raise ResumeError("GitHub Release creation timestamp is not UTC")
    return int("".join(match.groups()))


def restore(repository, tag, directory, gh, resume=None, commit=None, plan=None):
    if plan is not None and resume is None:
        raise ResumeError("the release plan needs its original resume state")
    if resume is not None:
        state = json.loads(resume.read_text())
        if not isinstance(state, dict):
            raise ResumeError("resume state file is not a JSON object")
        if state.get("coordinated") is True:
            return
        if plan is not None:
            release_pr.verify_plan_digest(plan, state["plan_sha256"])
            data = release_pr.load_plan(plan, repository, "beta" if release_pr.BETA.fullmatch(tag) else "release", commit)
            if data["tag"] != tag or data["build"] != state["build"]:
                raise ResumeError("release plan changed during signing")
            release_pr.check_baseline(data, gh)
    assets = release_assets(repository, tag, gh)
    if any(item["name"] in {"latest.json", "SHA256SUMS"} for item in assets):
        if plan is not None:
            raise ResumeError("the hub publisher took ownership during signing")
        return
    cached = {}
    descriptor = next((item for item in assets if item["name"] == "ci-latest.json"), None)
    if descriptor is not None:
        manifest_bytes = download(repository, tag, descriptor, gh)
        _validate_ci_manifest(manifest_bytes, commit)
        if plan is not None and hashlib.sha256(manifest_bytes).hexdigest() != state.get("manifest_sha256"):
            raise ResumeError("existing signed manifest changed during signing")
        cached["ci-latest.json"] = manifest_bytes
    directory = Path(directory)
    for item in assets:
        name = item["name"]
        if name.endswith(".exe.gz"):
            continue  # Native Windows verification stays with the hub publisher's exact verified bytes.
        if not (name.endswith(".gz") or name in {"install.sh", "VERSION", "ci-latest.json", "ci-SHA256SUMS"}):
            continue
        data = cached[name] if name in cached else download(repository, tag, item, gh)
        target = directory / name if name == "install.sh" else directory / "bin" / name
        target.parent.mkdir(parents=True, exist_ok=True)
        target.write_bytes(data)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("action", choices=("prepare", "restore"))
    parser.add_argument("--repository", required=True)
    parser.add_argument("--tag", required=True)
    parser.add_argument("--commit", required=True)
    parser.add_argument("--directory", type=Path)
    parser.add_argument("--plan", type=Path)
    parser.add_argument("--resume", type=Path, required=True)
    parser.add_argument("--output", type=Path)
    parser.add_argument("--gh", default="gh")
    args = parser.parse_args()
    if args.action == "prepare":
        build, has_manifest, coordinated = prepare(args.repository, args.tag, args.commit, args.resume, args.gh, args.plan)
        if args.output:
            args.output.write_text("number=%d\nmanifest=%s\ncoordinated=%s\n" %
                                   (build, "true" if has_manifest else "false", "true" if coordinated else "false"))
    else:
        if args.directory is None:
            parser.error("restore requires --directory")
        restore(args.repository, args.tag, args.directory, args.gh, args.resume, commit=args.commit, plan=args.plan)


if __name__ == "__main__":
    main()
