import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import unittest


DOCKER = Path(__file__).resolve().parent
ENTRYPOINT = DOCKER / "entrypoint.sh"


class EntrypointChownTests(unittest.TestCase):
    def _run_root_entrypoint(self, chown_mode):
        puid = "65432" if os.getuid() != 65432 else "65431"
        pgid = "65432" if os.getgid() != 65432 else "65431"
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            bin_dir = root / "bin"
            bin_dir.mkdir()
            home = root / "home"
            data = home / ".persona"
            (data / "docker").mkdir(parents=True)
            hub_json = data / "hub.json"
            hub_json.write_text('{"public_url":"https://hub.example"}\n', encoding="utf-8")
            ephemeral = data / "docker" / "db-password.new"
            ephemeral.write_text("temp-secret\n", encoding="utf-8")
            dangling = data / "dangling-link"
            os.symlink(str(data / "nonexistent-target"), dangling)

            passwd = root / "passwd"
            passwd.write_text(
                "root:x:0:0:root:/root:/bin/sh\npersona:x:1000:1000::/home/persona:/bin/sh\n",
                encoding="utf-8",
            )
            group = root / "group"
            group.write_text("root:x:0:\npersona:x:1000:\n", encoding="utf-8")
            chown_log = root / "chown.log"

            script = root / "entrypoint.sh"
            script.write_text(
                ENTRYPOINT.read_text(encoding="utf-8")
                .replace("/etc/passwd", str(passwd))
                .replace("/etc/group", str(group)),
                encoding="utf-8",
            )

            for name in ("find", "mkdir", "mktemp", "ln", "mv", "rm", "grep", "cat", "awk", "chmod"):
                os.symlink(shutil.which(name), bin_dir / name)

            stubs = {
                "id": '#!/bin/sh\n[ "$1" = -u ] && echo 0 || exit 1\n',
                "getent": '#!/bin/sh\nexit 1\n',
                "sed": '#!/bin/sh\nexit 0\n',
                "personad": '#!/bin/sh\nprintf "STARTED:%s\\n" "$*"\n',
                "chown": f'''#!/bin/sh
if [ "${{1:-}}" = -h ]; then shift; fi
owner="$1"; shift
rc=0
for p in "$@"; do
  case "$CHOWN_MODE:$p" in
    vanish:*/docker/db-password.new)
      rm -f "$p"
      echo "chown: $p: No such file or directory" >&2
      rc=1
      ;;
    perm_error:*/hub.json)
      echo "chown: $p: Operation not permitted" >&2
      rc=1
      ;;
    symlink_error:*/dangling-link)
      echo "chown: $p: Operation not permitted" >&2
      rc=1
      ;;
    *)
      if [ ! -e "$p" ] && [ ! -L "$p" ]; then
        echo "chown: $p: No such file or directory" >&2
        rc=1
      else
        printf '%s %s\\n' "$owner" "$p" >> "{chown_log}"
      fi
      ;;
  esac
done
exit "$rc"
''',
            }
            for name, content in stubs.items():
                path = bin_dir / name
                path.write_text(content, encoding="utf-8")
                path.chmod(0o755)

            env = {
                "PATH": str(bin_dir),
                "HOME": str(home),
                "PUID": puid,
                "PGID": pgid,
                "PERSONA_ADMIN_ACCESS": "lan",
                "CHOWN_MODE": chown_mode,
            }
            result = subprocess.run(
                ["/bin/sh", str(script), "hub", "slot", "--register", "--slot", "green"],
                env=env,
                capture_output=True,
                text=True,
                timeout=10,
            )
            chowned = chown_log.read_text(encoding="utf-8").splitlines() if chown_log.exists() else []
            return result, chowned, str(hub_json), f"{puid}:{pgid}"

    def test_entrypoint_tolerates_vanished_ephemeral_file_during_chown(self):
        result, chowned, hub_json, owner = self._run_root_entrypoint("vanish")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("STARTED:hub slot --register --slot green", result.stdout)
        self.assertIn(f"{owner} {hub_json}", chowned)

    def test_entrypoint_still_fails_on_real_chown_error(self):
        result, _, _, _ = self._run_root_entrypoint("perm_error")
        self.assertNotEqual(result.returncode, 0)
        self.assertNotIn("STARTED:", result.stdout)
        self.assertIn("Operation not permitted", result.stderr)

    def test_entrypoint_still_fails_on_dangling_symlink_chown_error(self):
        result, _, _, _ = self._run_root_entrypoint("symlink_error")
        self.assertNotEqual(result.returncode, 0)
        self.assertNotIn("STARTED:", result.stdout)
        self.assertIn("Operation not permitted", result.stderr)


if __name__ == "__main__":
    unittest.main()
