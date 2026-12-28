"""Exercise the publisher offline with a disposable Git remote and fake gh."""

import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile
import unittest

root = Path(__file__).resolve().parents[1]
manifest = Path("internal/manifest/stable.yaml")
branch = "automation/pins"

fake_gh = '''#!/usr/bin/env python3
import json, sys
from pathlib import Path

path = Path("state.json")
state = json.loads(path.read_text())
state["calls"].append(sys.argv[1:])
prs = state["prs"]
if sys.argv[1] == "label":
    print("security")
else:
    endpoint = sys.argv[2].split("/{repo}/")[1]
    fields = dict(x.split("=", 1) for x in sys.argv[3:] if "=" in x)
    if endpoint.startswith("issues?"):
        print("[[]]")
    elif endpoint.startswith("pulls?"):
        assert "state=all" in endpoint
        print(json.dumps([prs]))
    elif endpoint.startswith("pulls"):
        if endpoint == "pulls":
            prs.append(dict(number=len(prs)+1, state="open", merged_at=None, labels=[]))
        else:
            assert endpoint == "pulls/" + str(len(prs))
        prs[-1].update(fields)
        print(json.dumps(prs[-1]))
    elif endpoint.endswith("/comments"):
        state["comments"].append(fields["body"])
    elif endpoint.endswith("/labels"):
        prs[-1]["labels"] = [{"name": fields["labels[]"]}]
    elif endpoint.endswith("/labels/security"):
        prs[-1]["labels"] = []
    else:
        assert endpoint == "issues"
        state["issue"] = fields["body"]
path.write_text(json.dumps(state))
'''


class Publisher(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.dir = Path(tmp.name)
        self.env = dict(PATH=str(self.dir) + os.pathsep + os.environ["PATH"],
                        GIT_CONFIG_NOSYSTEM="1", HOME=tmp.name, GIT_ALLOW_PROTOCOL="file")
        self.state = self.dir / "state.json"
        self.state.write_text('{"calls": [], "comments": [], "prs": []}')
        gh = self.dir / "gh"
        gh.write_text(fake_gh)
        gh.chmod(0o755)
        self.git("init", "-q", "-b", "main")
        self.git("init", "-q", "--bare", "remote.git")
        self.git("remote", "add", "origin", str(self.dir / "remote.git"))
        (self.dir / manifest).parent.mkdir(parents=True)
        self.base = (root / manifest).read_text()
        (self.dir / manifest).write_text(self.base)
        self.git("add", str(manifest))
        self.git("-c", "user.name=test", "-c", "user.email=test@example.org", "commit", "-qm", "base")
        self.proposal = self.dir / "proposal"
        self.proposal.mkdir()
        self.pins = {}
        for name, repo in {"node": None, "pnpm": "pnpm/pnpm", "mise": "jdx/mise",
                           "restic": "restic/restic", "caddy": "caddyserver/caddy",
                           "lima": "lima-vm/lima", "ubuntu_image": None,
                           "tmux.resurrect": "tmux-plugins/tmux-resurrect",
                           "tmux.continuum": "tmux-plugins/tmux-continuum"}.items():
            key = name.replace("tmux.", "  ")
            if name in ("caddy", "mise", "restic", "lima"):
                key += ":\n  version"
            if name == "ubuntu_image":
                key += ':\n  ubuntu: "24.04"\n  codename: noble\n  version'
            value = self.base.split("\n" + key + ": ")[1].splitlines()[0].strip('"')
            source = (f"https://github.com/{repo}/security/advisories" if repo
                      else "https://cloud-images.ubuntu.com/releases/noble/" if name == "ubuntu_image"
                      else "https://nodejs.org/dist/index.json")
            self.pins[name] = dict(pin=name, current=value, newest=value, written=False,
                                   security="no", age_days=None, source=source)
        self.report = dict(pins=list(self.pins.values()))
        self.data = self.base

    def git(self, *args):
        return subprocess.check_output(["git", *args], cwd=self.dir, env=self.env, text=True).strip()

    def propose(self, step=1):
        self.data = re.sub(r'(?m)^(release: "[0-9]+\.[0-9]+\.)([0-9]+)"$',
                           lambda m: m[1] + str(int(m[2])+1) + '"', self.base)
        row = self.pins["node"]
        prefix, patch = row["current"].rsplit(".", 1)
        row.update(written=True, newest=prefix+"."+str(int(patch)+step), age_days=5)
        self.data = self.data.replace("node: "+row["current"], "node: "+row["newest"])

    def publish(self, check="success", reject=False):
        self.git("checkout", "-q", "--force", "--detach", "main")
        if check != "missing":
            (self.proposal / "pins.json").write_text(json.dumps(self.report))
            (self.proposal / "stable.yaml").write_text(self.data)
        result = subprocess.run([sys.executable, "-I", root / "scripts/pins.py", self.proposal / "pins.json"],
                                cwd=self.dir, env=dict(self.env, CHECK=check), capture_output=True)
        state = json.loads(self.state.read_text())
        if check == "missing":
            self.assertNotEqual(result.returncode, 0)
            self.assertFalse(state["prs"])
        elif reject:
            self.assertNotEqual(result.returncode, 0)
            self.assertFalse(state["calls"])
            self.assertFalse(self.git("ls-remote", "origin"))
        else:
            self.assertEqual(result.returncode, 0, result.stderr)
        return state

    def test_missing_report(self):
        self.assertIn("pin check failed", self.publish("missing")["issue"])

    def test_closed_proposal(self):
        self.propose()
        self.pins["node"]["security"] = "yes"
        state = self.publish()
        self.assertEqual(state["prs"][0]["title"], "fix(manifest): refresh pinned versions for security advisories")
        self.assertIn("Run `make pins` on this branch", state["prs"][0]["body"])
        self.assertEqual(state["prs"][0]["labels"], [{"name": "security"}])
        self.assertEqual(self.git("--git-dir=remote.git", "show", branch+":"+str(manifest)), self.data.strip())
        first = self.git("ls-remote", "origin")
        self.pins["node"]["age_days"] += 1
        self.assertEqual(len(self.publish()["prs"]), 1)
        self.assertEqual(self.git("ls-remote", "origin"), first)
        state["prs"][0]["state"] = "closed"
        self.state.write_text(json.dumps(state))
        self.git("--git-dir=remote.git", "branch", "-D", branch)
        self.data = re.sub(r'(?m)^release: ".*"$', 'release: "9999.1.0"', self.data)
        self.assertEqual(len(self.publish()["prs"]), 1)
        self.assertFalse(self.git("ls-remote", "origin"))
        self.propose(2)
        self.assertEqual(len(self.publish()["prs"]), 2)

    def test_stale_proposal(self):
        self.propose()
        self.assertEqual(self.publish()["prs"][0]["title"], "fix(manifest): refresh pinned versions")
        self.propose(2)
        state = self.publish("failure")
        self.assertEqual(state["prs"][0]["state"], "closed")
        self.assertIn("make check", state["comments"][0])
        self.assertIn("make check", state["issue"])
        self.publish()
        self.data = self.base
        p = self.pins["node"]
        p.update(newest=p["current"], written=False, age_days=None)
        p["error"] = "bad `@everyone` [link](https://invalid)"
        state = self.publish("skipped")
        self.assertNotIn("@everyone", state["issue"])
        self.assertEqual(state["prs"][-1]["state"], "open")
        del p["error"]
        state = self.publish("skipped")
        self.assertEqual(state["prs"][-1]["state"], "closed")
        self.assertEqual(len(state["comments"]), 2)
        self.assertTrue(all(len(c.splitlines()) == 1 for c in state["comments"]))

    def test_checksums_and_commit(self):
        self.propose()
        row = self.pins["tmux.continuum"]
        row.update(written=True, newest="b"*40, age_days=4)
        self.data = self.data.replace(row["current"], row["newest"])
        for name, size in (("caddy", 128), ("restic", 64), ("mise", 64), ("lima", 64), ("ubuntu_image", 64)):
            row = self.pins[name]
            newest = re.sub(r"[0-9]+$", lambda m: str(int(m[0])+1), row["current"])
            row.update(written=True, newest=newest, age_days=3)
            before, section = self.data.split("\n" + name + ":\n")
            section = section.replace(row["current"], row["newest"], 1)
            section = re.sub(r"(    (?:(?:darwin|linux)-)?(?:amd64|arm64): )[0-9a-f]+", lambda m: m[1]+"a"*size,
                             section, count=3 if name == "lima" else 2)
            self.data = before + "\n" + name + ":\n" + section
        valid = self.data
        self.data = self.data.replace("a"*128, "a"*64, 1)
        self.publish(reject=True)
        self.data = valid
        state = self.publish()
        self.assertEqual(self.git("--git-dir=remote.git", "show", branch+":"+str(manifest)), valid.strip())
        state["prs"][0]["state"] = "closed"
        self.state.write_text(json.dumps(state))
        self.data = valid.replace("a"*128, "b"*128, 1)
        self.assertEqual(len(self.publish()["prs"]), 2)

    def test_untrusted_data(self):
        self.propose()
        good = self.data
        for bad in (good + "# pin-waiver: {}\n", good.replace("stable", "other"),
                    good.replace("series: ", "series: 30 # "),
                    good.replace("gpg_fingerprint: ", "gpg_fingerprint: 0"),
                    good.replace("amd64: ", "amd64: f", 1),
                    good.replace("node: ", "node: !tag "), good.replace("\n", "\r\n"),
                    good.replace("release: ", "release: &alias ")):
            self.data = bad
            self.publish(reject=True)
        self.data = good
        p = self.pins["node"]
        for key in ("pin", "source", "current", "newest", "security", "newer_major", "age_days", "security_days"):
            original = p.copy()
            p[key] = str(p.get(key, "1.2.3")) + ")\n@everyone"
            self.publish(reject=True)
            p.clear()
            p.update(original)

    def test_workflow(self):
        workflow = (root / ".github/workflows/pins.yml").read_text()
        self.assertIn("\n  publish:", workflow)
        read, write = workflow.split("\n  publish:")
        self.assertIn("contents: read", read)
        self.assertNotIn(": write", read)
        # The mise from main's manifest, checked, and nothing from a cache
        # that other jobs can write.
        for line in ('git show "${GITHUB_SHA}:internal/manifest/stable.yaml"', "sha256sum -c -",
                     "version: ${{ steps.mise.outputs.version }}", "sha256: ${{ steps.mise.outputs.sha256 }}", "cache: false"):
            self.assertIn(line, read)
        self.assertIn("actions/upload-artifact@", read)
        self.assertIn("contents: write", write)
        self.assertIn("actions/checkout@", write)
        self.assertIn("actions/download-artifact@", write)
        self.assertNotIn("needs.refresh.outputs.check !=", write)
        self.assertIn("!cancelled() && steps.download.outcome != 'skipped'", write)
        self.assertIn("steps.download.outcome == 'success' && needs.refresh.outputs.check || 'missing'", write)
        self.assertEqual(re.findall(r"run: (.*)", write), ['python3 -I scripts/pins.py "$RUNNER_TEMP/proposal/pins.json"'])
        self.assertNotIn("mise", write)
        for action in re.findall(r"uses: (\S+)", workflow):
            self.assertRegex(action, "@[a-f0-9]{40}$")


if __name__ == "__main__":
    unittest.main()
