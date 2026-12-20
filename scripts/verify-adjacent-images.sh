#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
CURRENT_IMAGE="${1:-private-skill-hub:upgrade-current}"
LEGACY_REV="${LEGACY_REV:-09c2e48}"
LEGACY_IMAGE="${2:-private-skill-hub:upgrade-legacy}"
PASSWORD="image-upgrade-test-password"
SKILL_NAME="Legacy image upgrade Skill"
RUN_AS_USER="$(id -u):$(id -g)"

WORK="$(mktemp -d)"
CONTAINERS=()

cleanup() {
  for name in "${CONTAINERS[@]:-}"; do
    docker rm --force "$name" >/dev/null 2>&1 || true
  done
  rm -rf "$WORK"
}
trap cleanup EXIT

if ! docker image inspect "$CURRENT_IMAGE" >/dev/null 2>&1; then
  docker build --build-arg VERSION="${CURRENT_IMAGE}" -t "$CURRENT_IMAGE" "$ROOT"
fi

legacy_source="$WORK/legacy-source"
mkdir -p "$legacy_source"
if ! git -C "$ROOT" cat-file -e "${LEGACY_REV}^{commit}" 2>/dev/null; then
  echo "missing baseline git commit ${LEGACY_REV}: adjacent-image verification requires full git history (CI checkout fetch-depth: 0; locally run git fetch --unshallow)" >&2
  exit 1
fi
git -C "$ROOT" archive --format=tar "$LEGACY_REV" | tar -x -C "$legacy_source"
docker build --build-arg VERSION="$LEGACY_REV" -t "$LEGACY_IMAGE" "$legacy_source"

free_port() {
  python3 - <<'PY'
import socket
s = socket.socket()
s.bind(("127.0.0.1", 0))
print(s.getsockname()[1])
s.close()
PY
}

run_app() {
  local image="$1" name="$2" data="$3" port="$4"
  mkdir -p "$data"
  # The image declares a non-root USER, but a bind mount owned by another UID
  # cannot be chmod'ed by the container runtime user. Keep the production
  # non-root check in the CI smoke step; for this disposable host-mounted
  # upgrade fixture use the runner's UID/GID so the application can own and
  # chmod its data directory while this fixture can inspect and mutate files
  # directly from the runner.
  chmod 0700 "$data"
  CONTAINERS+=("$name")
  docker run --detach --name "$name" --read-only --user "$RUN_AS_USER" \
    --tmpfs /tmp:rw,noexec,nosuid,size=16m \
    --volume "$data:/data" \
    --publish "127.0.0.1:${port}:8080" \
    -e "SKILLS_ACCESS_PASSWORD=$PASSWORD" \
    -e SKILLS_LOCAL_HTTP=1 \
    -e SKILLS_LISTEN_ADDR=0.0.0.0:8080 \
    "$image" >/dev/null
  for _ in $(seq 1 40); do
    if curl --fail --silent "http://127.0.0.1:${port}/healthz" >/dev/null; then
      return 0
    fi
    if [[ "$(docker inspect --format '{{.State.Running}}' "$name" 2>/dev/null || true)" != "true" ]]; then
      docker logs "$name" || true
      echo "container $name exited before becoming healthy" >&2
      return 1
    fi
    sleep 0.5
  done
  docker logs "$name" || true
  echo "container $name did not become healthy" >&2
  return 1
}

login_and_csrf() {
  local base="$1" jar="$2" response="$3"
  local status
  status=$(curl --fail --silent --cookie-jar "$jar" --data-urlencode "password=$PASSWORD" \
    -o "$response" --write-out '%{http_code}' -X POST "$base/login")
  if [[ "$status" == "303" ]]; then
    curl --fail --silent --cookie "$jar" --cookie-jar "$jar" -o "$response" "$base/app"
  fi
  sed -n 's/.*<meta name="csrf-token" content="\([^"]*\)">.*/\1/p' "$response" | head -1
}

create_skill() {
  local base="$1" jar="$2" csrf="$3"
  local status
  status=$(curl --silent --output /dev/null --write-out '%{http_code}' \
    --cookie "$jar" --data-urlencode "_csrf=$csrf" \
    --data-urlencode "name=$SKILL_NAME" \
    --data-urlencode "summary=Created by the adjacent legacy image" \
    --data-urlencode "category=其他" \
    --data-urlencode "description=# Legacy image upgrade Skill" \
    -X POST "$base/skills")
  [[ "$status" == "303" ]]
}

page_contains_skill() {
  local base="$1" jar="$2"
  curl --fail --silent --cookie "$jar" "$base/" | grep -F "$SKILL_NAME" >/dev/null
}

stop_app() {
  docker rm --force "$1" >/dev/null
}

echo "== Successful migration and complete pre-migration snapshot =="
successful_data="$WORK/successful-data"
successful_port="$(free_port)"
run_app "$LEGACY_IMAGE" "upgrade-legacy-$$" "$successful_data" "$successful_port"
successful_base="http://127.0.0.1:${successful_port}"
successful_jar="$WORK/successful.cookies"
successful_csrf="$(login_and_csrf "$successful_base" "$successful_jar" "$WORK/legacy-login.html")"
[[ -n "$successful_csrf" ]]
create_skill "$successful_base" "$successful_jar" "$successful_csrf"
curl --fail --silent --cookie "$successful_jar" \
  --header "X-CSRF-Token: $successful_csrf" \
  --data-urlencode "_csrf=$successful_csrf" \
  -o "$WORK/legacy-backup.zip" -X POST "$successful_base/backup/export"
python3 - "$WORK/legacy-backup.zip" <<'PY'
import sys, zipfile
with zipfile.ZipFile(sys.argv[1]) as archive:
    assert "manifest.json" in archive.namelist()
PY
stop_app "upgrade-legacy-$$"

successful_port="$(free_port)"
run_app "$CURRENT_IMAGE" "upgrade-current-$$" "$successful_data" "$successful_port"
successful_base="http://127.0.0.1:${successful_port}"
successful_jar="$WORK/current.cookies"
successful_csrf="$(login_and_csrf "$successful_base" "$successful_jar" "$WORK/current-login.html")"
[[ -n "$successful_csrf" ]]
page_contains_skill "$successful_base" "$successful_jar"
python3 - "$successful_data/internal-snapshots" <<'PY'
import hashlib, json, pathlib, sys
root = pathlib.Path(sys.argv[1])
snapshots = sorted(root.glob("pre-migration-21-to-22-*"))
assert len(snapshots) == 1, snapshots
snapshot = snapshots[0]
manifest = json.loads((snapshot / "manifest.json").read_text())
assert manifest["fromSchemaVersion"] == 21
assert manifest["toSchemaVersion"] == 22
database = snapshot / manifest["database"]["path"]
assert database.is_file()
assert hashlib.sha256(database.read_bytes()).hexdigest() == manifest["database"]["sha256"]
files = manifest.get("files") or []
assert isinstance(files, list), files
for entry in files:
    data = (snapshot / entry["path"]).read_bytes()
    assert hashlib.sha256(data).hexdigest() == entry["sha256"]
PY
stop_app "upgrade-current-$$"

echo "== Legacy image refuses an upgraded volume =="
set +e
legacy_output=$(timeout 15 docker run --rm --read-only \
  --user "$RUN_AS_USER" \
  --volume "$successful_data:/data" \
  -e "SKILLS_ACCESS_PASSWORD=$PASSWORD" \
  -e SKILLS_LOCAL_HTTP=1 \
  -e SKILLS_LISTEN_ADDR=0.0.0.0:8080 \
  "$LEGACY_IMAGE" 2>&1)
legacy_status=$?
set -e
if [[ "$legacy_status" -eq 0 || "$legacy_status" -eq 124 ]]; then
  echo "legacy image did not reject newer data: $legacy_output" >&2
  exit 1
fi
grep -qi "newer" <<<"$legacy_output"

echo "== Old backup restore returns the legacy image to service =="
restored_data="$WORK/restored-data"
restored_port="$(free_port)"
run_app "$LEGACY_IMAGE" "upgrade-restored-$$" "$restored_data" "$restored_port"
restored_base="http://127.0.0.1:${restored_port}"
restored_jar="$WORK/restored.cookies"
login_and_csrf "$restored_base" "$restored_jar" "$WORK/restored-login.html" >/dev/null
home_csrf=$(curl --fail --silent --cookie "$restored_jar" "$restored_base/" | \
  sed -n 's/.*<meta name="csrf-token" content="\([^"]*\)">.*/\1/p' | head -1)
[[ -n "$home_csrf" ]]
status=$(curl --silent --output /dev/null --write-out '%{http_code}' \
  --cookie "$restored_jar" \
  -F "_csrf=$home_csrf" -F "confirm=restore" \
  -F "backup=@$WORK/legacy-backup.zip;type=application/zip" \
  "$restored_base/backup/restore")
[[ "$status" == "303" ]]
page_contains_skill "$restored_base" "$restored_jar"
stop_app "upgrade-restored-$$"

echo "== Failed migration leaves data at schema 21 and does not listen =="
failed_data="$WORK/failed-data"
failed_port="$(free_port)"
run_app "$LEGACY_IMAGE" "upgrade-legacy-failure-$$" "$failed_data" "$failed_port"
stop_app "upgrade-legacy-failure-$$"
python3 - "$failed_data/skill-web.db" <<'PY'
import sqlite3, sys
with sqlite3.connect(sys.argv[1]) as database:
    database.execute("ALTER TABLE repository ADD COLUMN data_format INTEGER NOT NULL DEFAULT 1")
PY
failed_port="$(free_port)"
set +e
failed_output=$(timeout 15 docker run --rm --read-only \
  --user "$RUN_AS_USER" \
  --tmpfs /tmp:rw,noexec,nosuid,size=16m \
  --volume "$failed_data:/data" \
  --publish "127.0.0.1:${failed_port}:8080" \
  -e "SKILLS_ACCESS_PASSWORD=$PASSWORD" \
  -e SKILLS_LOCAL_HTTP=1 \
  -e SKILLS_LISTEN_ADDR=0.0.0.0:8080 \
  "$CURRENT_IMAGE" 2>&1)
failed_rc=$?
set -e
if [[ "$failed_rc" -eq 0 || "$failed_rc" -eq 124 ]]; then
  echo "failed migration exited incorrectly or kept listening: rc=$failed_rc output=$failed_output" >&2
  exit 1
fi
if curl --fail --silent --max-time 1 "http://127.0.0.1:${failed_port}/healthz" >/dev/null 2>&1; then
  echo "failed migration exposed a listening service" >&2
  exit 1
fi
python3 - "$failed_data/skill-web.db" "$failed_data/internal-snapshots" <<'PY'
import sqlite3, sys
with sqlite3.connect(sys.argv[1]) as database:
    version = database.execute("SELECT MAX(version) FROM schema_migrations").fetchone()[0]
    assert version == 21, version
    name = database.execute("SELECT name FROM skills WHERE id = 'legacy-skill'").fetchone()
    assert name is None or name[0] == "Legacy image upgrade Skill"
from pathlib import Path
snapshots = list(Path(sys.argv[2]).glob("pre-migration-21-to-22-*"))
assert len(snapshots) == 1, snapshots
PY

echo "Adjacent image upgrade verification passed."
