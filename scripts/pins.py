"""Publish the pins job's JSON report. Only the workflow calls this script."""

import hashlib
import json
import os
from pathlib import Path
import re
import subprocess
import sys

branch = "automation/pins"
marker = "<!-- keelbox:pinrefresh -->"
manifest = Path("internal/manifest/stable.yaml")
version = r"[0-9]{1,6}\.[0-9]{1,6}\.[0-9]{1,6}"
repos = {"mise": "jdx/mise", "caddy": "caddyserver/caddy", "restic": "restic/restic",
         "lima": "lima-vm/lima", "ubuntu_image": None, "pnpm": "pnpm/pnpm", "tmux.resurrect": "tmux-plugins/tmux-resurrect",
         "tmux.continuum": "tmux-plugins/tmux-continuum", "node": None}
sources = {"node": "https://nodejs.org/dist/index.json",
           "ubuntu_image": "https://cloud-images.ubuntu.com/releases/noble/"}
sizes = {"mise": 64, "restic": 64, "caddy": 128, "lima": 64, "ubuntu_image": 64}
# Lima and its image only run on Apple silicon.
arches = {name: ("arm64",) if name in ("lima", "ubuntu_image") else ("amd64", "arm64") for name in sizes}


def require(condition):
    if not condition:
        raise ValueError("Invalid pin proposal.")


def values(data):
    # Mask only the exact scalar positions in the current manifest layout.
    # Compare the remaining text byte for byte, including comments and quotes.
    lines = data.decode("utf-8").split("\n")
    fields = {}
    section = ""
    for i, line in enumerate(lines):
        if re.fullmatch(r"[a-z_]+:", line):
            section = line[:-1]
        patterns = {"release": f'"({version})"', "node": f"({version})", "pnpm": f"({version})"}
        if section in sizes:
            patterns["  version"] = r'"(20[0-9]{6}(?:\.[0-9]{1,3})?)"' if section == "ubuntu_image" else f"({version})"
            for arch in arches[section]:
                patterns["    " + arch] = f"([0-9a-f]{{{sizes[section]}}})"
        if section == "tmux":
            patterns.update({"  resurrect": "([0-9a-f]{40})", "  continuum": "([0-9a-f]{40})"})
        key, _, raw = line.partition(": ")
        if key not in patterns:
            continue
        match = re.fullmatch(patterns[key], raw)
        name = section + "." + key.strip() if key.startswith(" ") else key
        require(match and name not in fields)
        fields[name] = match[1]
        lines[i] = line.replace(match[1], "")
    return fields, lines


def validate(report, proposed, check):
    old, original = values(manifest.read_bytes())
    new, masked = values(proposed)
    require(original == masked and old.keys() == new.keys())
    changed = {k for k in old if old[k] != new[k]}
    require(check in ("success", "failure", "skipped") and bool(changed) == (check != "skipped"))
    if changed:
        require("release" in changed and number(new["release"]) > number(old["release"]))
        changed.remove("release")
        require(changed)
    seen = set()
    for p in report["pins"] or []:
        name = p["pin"]
        require(name in repos and name not in seen)
        seen.add(name)
        key = name + ".version" if name in sizes else name
        require(p["current"] == old[key] and p["written"] is (key in changed))
        require(p["security"] in ("yes", "no", "unknown"))
        if "newer_major" in p:
            require(re.fullmatch(version, p["newer_major"]))
        source = sources.get(name) or "https://github.com/" + repos[name] + "/security/advisories"
        require(p["source"] == source or (repos[name] and re.fullmatch(
            re.escape(source) + r"/GHSA-[a-z0-9]{4}-[a-z0-9]{4}-[a-z0-9]{4}", p["source"])))
        for age in (p.get("security_days", 0), p["age_days"] if p["age_days"] is not None else 0):
            require(type(age) is int and 0 <= age <= 999999)
        if p["written"]:
            require(p["newest"] == new[key] and p["age_days"] is not None)
            require(p["security"] != "unknown" and not p.get("error") and not report.get("error"))
            if not name.startswith("tmux."):
                require(number(new[key]) > number(old[key]))
                require(name in ("mise", "ubuntu_image") or number(old[key])[0] == number(new[key])[0])
            changed.remove(key)
            if name in sizes:
                for arch in arches[name]:
                    changed.remove(name + "." + arch)
    require(not changed and (seen == repos.keys() or report.get("error")))


def number(value):
    return tuple(map(int, value.split(".")))


def run(*args):
    return subprocess.check_output(args, text=True).strip()


def api(endpoint, *args):
    result = run("gh", "api", "repos/{owner}/{repo}/" + endpoint, *args)
    return json.loads(result) if result else None


def issue(report):
    notes = []
    if report.get("error"):
        notes.append("The pin check failed. See the workflow run.")
    for p in report["pins"] or []:
        name = p["pin"]
        if p.get("error"):
            notes.append(f"The {name} check failed. See the workflow report.")
        if p.get("newer_major"):
            notes.append(f"{name} has a newer major, {p['newer_major']}.")
        if p.get("fix_note"):
            notes.append(f"The {name} pin needs manual review.")
        if p.get("security_days", 0) > 7:
            notes.append(f"{name} has waited {p['security_days']} days for a "
                         f"[security update]({p['source']}).")
    if os.environ["CHECK"] == "failure":
        notes.append("The proposed manifest failed `make check`.")
    # Include closed issues so a recurrence reopens the same conversation.
    pages = api("issues?creator=github-actions%5Bbot%5D&state=all&per_page=100",
                "--paginate", "--slurp")
    previous = next((i for page in pages for i in page if "pull_request" not in i
                     and (i["body"] or "").startswith(marker)), None)
    if notes:
        body = marker + "\n\n" + "\n".join("- " + note for note in notes)
        if previous:
            api(f"issues/{previous['number']}", "-X", "PATCH", "-f", "state=open", "-f", "body=" + body)
        else:
            api("issues", "-f", "title=Review outstanding manifest pins", "-f", "body=" + body)
    elif previous and previous["state"] == "open":
        api(f"issues/{previous['number']}", "-X", "PATCH", "-f", "state=closed")


def pull_request(report, proposed, check):
    pins = report["pins"] or []
    pages = api("pulls?base=main&state=all&head={owner}:" + branch + "&per_page=100",
                "--paginate", "--slurp")
    prs = [pr for page in pages for pr in page]
    current = next((pr for pr in prs if pr["state"] == "open"), None)
    if check != "success":
        if check == "failure":
            reason = "The latest proposal failed `make check`."
        elif report.get("error") or any(p.get("error") for p in pins):
            return
        else:
            reason = "There are no eligible pin changes."
        if current:
            n = current["number"]
            api(f"issues/{n}/comments", "-f", "body=" + reason)
            api(f"pulls/{n}", "-X", "PATCH", "-f", "state=closed",
                "-f", "body=" + (current["body"] or "") + "\n<!-- superseded -->")
        return

    # A closed proposal remains recognisable after branch deletion or a
    # change elsewhere on main. A failed check can pass on a later run.
    fields, _ = values(proposed)
    del fields["release"]
    data = json.dumps(fields, sort_keys=True).encode()
    digest = "<!-- pins:" + hashlib.sha256(data).hexdigest() + " -->"
    if not current and any(not pr["merged_at"] and digest in (pr["body"] or "")
                           and "<!-- superseded -->" not in pr["body"] for pr in prs):
        return
    manifest.write_bytes(proposed)
    changed = [p for p in pins if p["written"]]
    security = any(p["security"] == "yes" for p in changed)
    title = "fix(manifest): refresh pinned versions"
    if security:
        title += " for security advisories"
    body = ["| Pin | Old | New | Age | Old pin affected | Source |",
            "|---|---|---|---|---|---|"]
    for p in changed:
        body.append("| {pin} | `{current}` | `{newest}` | {age_days} days | "
                    "{security} | [Vendor]({source}) |".format(**p))
    body += ["", "The pins job ran `make check` on this manifest. It passed.",
             "Run `make pins` on this branch before merging. The job that pushes the branch "
             "checks only the shape of the changes. It does not verify the signed checksums.",
             "With `GITHUB_TOKEN`, CI needs a maintainer to select **Approve workflows to run** "
             "on the pull request. If no runs appear, close and reopen it as a maintainer.", "", digest]

    # Leave an identical tree alone so that updating the ages in the table
    # does not invalidate CI or reviews.
    git = ("git", "-c", "credential.helper=!gh auth git-credential")
    ref = "refs/heads/" + branch
    old = run(*git, "ls-remote", "origin", ref).split("\t")[0]
    if old:
        run(*git, "fetch", "--depth=1", "origin", ref)
    run("git", "add", "--", "internal/manifest/stable.yaml")
    if not old or run("git", "write-tree") != run("git", "rev-parse", old + "^{tree}"):
        run("git", "-c", "user.name=github-actions[bot]", "-c",
            "user.email=41898282+github-actions[bot]@users.noreply.github.com", "commit", "-m", title)
        run(*git, "push", f"--force-with-lease={ref}:{old}", "origin", "HEAD:" + ref)

    fields = ("-f", "title=" + title, "-f", "body=" + "\n".join(body))
    if current:
        pr = api(f"pulls/{current['number']}", "-X", "PATCH", *fields)
    else:
        pr = api("pulls", "-f", "head=" + branch, "-f", "base=main", *fields)
    labels = f"issues/{pr['number']}/labels"
    labelled = any(label["name"] == "security" for label in pr["labels"])
    if security and not labelled:
        if not run("gh", "label", "list", "--search", "security", "--json", "name",
                   "--jq", '.[] | select(.name=="security") | .name'):
            run("gh", "label", "create", "security", "--color", "b60205")
        api(labels, "-f", "labels[]=security")
    elif labelled and not security:
        api(labels + "/security", "-X", "DELETE")


if __name__ == "__main__":
    check = os.environ["CHECK"]
    if check == "missing":
        issue({"error": "missing report", "pins": []})
        sys.exit(1)
    source = Path(sys.argv[1])
    candidate = source.with_name("stable.yaml")
    for file in (source, candidate):
        require(file.is_file() and not file.is_symlink() and file.stat().st_size <= 1024 * 1024)
    report = json.loads(source.read_bytes())
    proposed = candidate.read_bytes()
    validate(report, proposed, check)
    issue(report)
    pull_request(report, proposed, check)
