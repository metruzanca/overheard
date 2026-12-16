#!/usr/bin/env bash
# Check tracked shell scripts and the scripts embedded in mise.toml tasks.
set -euo pipefail
cd "$(git rev-parse --show-toplevel)"

while IFS= read -r script; do
	[ -n "$script" ] || continue
	bash -n "$script"
done < <(git ls-files --cached --others --exclude-standard '*.sh')

python3 - <<'PY'
import pathlib
import subprocess
import sys
import tempfile
import tomllib

data = tomllib.loads(pathlib.Path("mise.toml").read_text())
failed = False
for name, task in data.get("tasks", {}).items():
    if not isinstance(task, dict):
        continue
    run = task.get("run")
    if not isinstance(run, str):
        continue
    with tempfile.NamedTemporaryFile("w", suffix=".sh", delete=False) as f:
        f.write(run)
        path = f.name
    result = subprocess.run(["bash", "-n", path])
    pathlib.Path(path).unlink()
    if result.returncode != 0:
        print(f"mise task {name}: bash syntax check failed", file=sys.stderr)
        failed = True
if failed:
    sys.exit(1)
PY
