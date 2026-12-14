#!/usr/bin/env python3
import json
import re
import subprocess
import sys
from datetime import datetime, timezone
from pathlib import Path

TAG = re.compile(r"houzzkit-firmware-(ubuntu|armbian)-(\d{4}_\d{2}_\d{2})(?:_([1-9][0-9]*))?")
BOARD = "houzzkit-force1"
MAX_PER_FLAVOR = 4
MAX_LOOKUPS_PER_FLAVOR = 8


def build_index(pages, load_metadata):
    candidates = []
    for page in pages:
        for release in page:
            tag = release["tag_name"]
            match = TAG.fullmatch(tag)
            if not match or release["draft"] or release["prerelease"] or not release["published_at"]:
                continue
            flavor, day, serial = match.groups()
            candidates.append(((day, int(serial or 0)), flavor, release))

    items = []
    counts = {"ubuntu": 0, "armbian": 0}
    lookups = counts.copy()
    incomplete_flavors = set()
    for _, flavor, release in sorted(candidates, key=lambda item: item[0], reverse=True):
        if flavor in incomplete_flavors or counts[flavor] == MAX_PER_FLAVOR or lookups[flavor] == MAX_LOOKUPS_PER_FLAVOR:
            continue
        tag = release["tag_name"]
        image = f"{tag}.img.zst"
        names = {f"{tag}.json", f"{tag}.sha256", image, "manifest.json"}
        assets = [
            {key: asset[key] for key in ("name", "size", "state")}
            for asset in release["assets"]
            if asset["state"] == "uploaded" and asset["size"] > 0
            and (asset["name"] in names or asset["name"].startswith(image + ".part-"))
        ]
        uploaded = {asset["name"] for asset in assets}
        if not {f"{tag}.json", f"{tag}.sha256"} <= uploaded:
            continue
        if image not in uploaded and not any(name.startswith(image + ".part-") for name in uploaded):
            continue
        lookups[flavor] += 1
        try:
            metadata = load_metadata(tag)
        except (subprocess.SubprocessError, ValueError) as error:
            print(f"Leaving {flavor} to the API fallback: metadata for {tag} is unreadable: {error}",
                  file=sys.stderr)
            incomplete_flavors.add(flavor)
            continue
        if not isinstance(metadata, dict):
            print(f"Leaving {flavor} to the API fallback: metadata for {tag} is malformed",
                  file=sys.stderr)
            incomplete_flavors.add(flavor)
            continue
        if (metadata.get("version") != tag or metadata.get("flavor") != flavor
                or metadata.get("board") != BOARD or not metadata.get("partition_layout_id")):
            print(f"Skipping incompatible metadata for {tag}", file=sys.stderr)
            continue
        items.append({
            "tag_name": tag,
            "body": (release.get("body") or "")[:4000],
            "published_at": release["published_at"],
            "assets": assets,
            "metadata": {key: metadata[key] for key in (
                "version", "flavor", "board", "partition_layout_id"
            )},
        })
        counts[flavor] += 1

    items = [item for item in items if item["metadata"]["flavor"] not in incomplete_flavors]
    if candidates and not items:
        raise ValueError("No published firmware has readable, compatible metadata")
    return {
        "schema": 1,
        "generated_at": datetime.now(timezone.utc).isoformat(timespec="seconds"),
        "releases": items,
    }


def main():
    repository, output = sys.argv[1:]
    pages = json.loads(subprocess.check_output(
        ["gh", "api", "--paginate", "--slurp", f"repos/{repository}/releases?per_page=100"],
        timeout=60,
    ))

    def load_metadata(tag):
        return json.loads(subprocess.check_output(
            ["gh", "release", "download", tag, "--repo", repository,
             "--pattern", f"{tag}.json", "--output", "-"],
            timeout=10,
        ))

    index = build_index(pages, load_metadata)
    path = Path(output)
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(json.dumps(index, ensure_ascii=False, separators=(",", ":")) + "\n",
                    encoding="utf-8")


if __name__ == "__main__":
    main()
