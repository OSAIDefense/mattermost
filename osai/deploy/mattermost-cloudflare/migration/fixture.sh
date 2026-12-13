#!/bin/bash
set -euo pipefail
umask 077
export PGSERVICE=mm_migration
here=$(dirname "$(realpath "$0")")
work=$(mktemp -d)
src="s4678-mm-src-$$"
dst="s4678-mm-dst-$$"
cleanup() {
  sudo -n docker rm -f "$src" "$dst" >/dev/null 2>&1 || true
  rm -rf "$work"
}
trap cleanup EXIT
for n in 16 18; do
  container=$src
  [[ $n == 16 ]] || container=$dst
  sudo -n docker run --pull never --network none --name "$container" -d \
    --tmpfs /var/lib/postgresql:rw,size=256m --tmpfs /var/run/postgresql:rw \
    -e PGDATA=/var/lib/postgresql/fixture -e POSTGRES_HOST_AUTH_METHOD=trust \
    -e POSTGRES_DB=mmfixture "pgvector/pgvector:pg$n" >/dev/null
  for i in {1..30}; do
    if sudo -n docker exec "$container" psql -U postgres -d mmfixture -Atqc 'SELECT 1' >/dev/null 2>&1; then
      break
    fi
    sleep 1
  done
  sudo -n docker exec -i "$container" sh -ec 'cat >/dev/shm/mm-service' <<CONF
[mm_migration]
user=postgres
dbname=mmfixture
CONF
  cat > "$work/$n" <<WRAP
#!/bin/sh
exec sudo -n docker exec -i -e PGSERVICEFILE=/dev/shm/mm-service -e PGSERVICE="\$PGSERVICE" $container "\$@"
WRAP
  chmod 700 "$work/$n"
done
"$work/16" psql -X -v ON_ERROR_STOP=1 >/dev/null <<'SQL'
CREATE TABLE users (id text PRIMARY KEY, props jsonb);
INSERT INTO users VALUES ('u', '{"b":1,"a":2}');
CREATE TABLE posts (id text PRIMARY KEY, message text);
INSERT INTO posts VALUES ('p', E'private synthetic message\nline two');
CREATE TABLE fileinfo (id text PRIMARY KEY, path text, thumbnailpath text, previewpath text, deleteat bigint);
INSERT INTO fileinfo VALUES ('f', 'team/path/sample', '', '', 0);
SQL
mkdir -p "$work/stage" "$work/files/team/path" "$work/roundtrip/team/path"
printf 'synthetic file data\x00' > "$work/files/team/path/sample"
cp -a "$work/files/." "$work/roundtrip"
python3 "$here/migrate.py" capture "$work/stage" --db-wrapper "$work/16"
python3 "$here/migrate.py" restore "$work/stage" --db-wrapper "$work/18" --target-db mmfixture --target-role postgres
python3 "$here/migrate.py" verify-files "$work/stage" --source-files "$work/files" --destination-files "$work/roundtrip"
if python3 "$here/migrate.py" restore "$work/stage" --db-wrapper "$work/18" --target-db mmfixture --target-role postgres; then
  exit 1
fi
PGSERVICE=incorrect python3 "$here/migrate.py" verify-db "$work/stage" --db-wrapper "$work/18" --target-db mmfixture --target-role postgres
if PGSERVICE=incorrect python3 "$here/migrate.py" verify-db "$work/stage" --db-wrapper "$work/18" --target-db other --target-role postgres; then
  exit 1
fi
"$work/16" psql -X -v ON_ERROR_STOP=1 -c "CREATE SEQUENCE witness_guard" >/dev/null
mkdir -m 700 "$work/seq"
if python3 "$here/migrate.py" capture "$work/seq" --db-wrapper "$work/16"; then
  exit 1
fi
"$work/18" psql -X -v ON_ERROR_STOP=1 -c "UPDATE posts SET message='changed'" >/dev/null
if PGSERVICE=incorrect python3 "$here/migrate.py" verify-db "$work/stage" --db-wrapper "$work/18" --target-db mmfixture --target-role postgres; then
  exit 1
fi
printf changed > "$work/roundtrip/team/path/sample"
if python3 "$here/migrate.py" verify-files "$work/stage" --source-files "$work/files" --destination-files "$work/roundtrip"; then
  exit 1
fi
python3 - "$here" "$work" <<'PYTHON'
import io
import json
from pathlib import Path
import sys
import tarfile

sys.path.insert(0, sys.argv[1])
from migrate import LEGACY_KEYS, LEGACY_BUNDLES, bundle_witness, manifest, transfer_files

work = Path(sys.argv[2])
root = work / "files"
(root / "plugins").mkdir()
upload = root / "team" / "path" / "dynamic.tar.gz"
upload.write_bytes(b"synthetic user content")


def bundle(file, plugin, size):
    with tarfile.open(file, "w:gz") as archive:
        data = json.dumps({"id": plugin}).encode()
        info = tarfile.TarInfo("plugin.json")
        info.size = len(data)
        archive.addfile(info, io.BytesIO(data))
    with file.open("r+b") as output:
        output.truncate(size)


def rejected(witness, phrase):
    try:
        transfer_files(root, manifest(root), witness)
    except ValueError as error:
        assert phrase in str(error), error
    else:
        raise AssertionError(f"expected rejection: {phrase}")


for key, plugin in LEGACY_KEYS.items():
    bundle(root / key, plugin, LEGACY_BUNDLES[plugin])
witness = work / "bundle-witness.json"
witness.write_text(json.dumps(bundle_witness(root, manifest(root))))
data, flags = transfer_files(root, manifest(root), witness)
assert set(data) == {"team/path/sample", "team/path/dynamic.tar.gz"}
assert flags[::2] == ["--exclude", "--exclude"]
assert set(flags[1::2]) == LEGACY_KEYS.keys()

rejected(None, "require the approved private witness")
extra = root / "plugins" / "unknown.tar.gz"
extra.write_bytes(b"extra archived plugin")
rejected(witness, "inventory differs")
extra.unlink()
key, plugin = next(iter(LEGACY_KEYS.items()))
bundle(root / key, "org.synthetic.wrong", LEGACY_BUNDLES[plugin])
rejected(witness, "ID differs")
bundle(root / key, plugin, LEGACY_BUNDLES[plugin] - 1)
rejected(witness, "size changed")
bundle(root / key, plugin, LEGACY_BUNDLES[plugin])
pins = bundle_witness(root, manifest(root))
pins[key]["sha256"] = "0" * 64
witness.write_text(json.dumps(pins))
rejected(witness, "hashes differ")
assert upload.is_file() and all((root / key).is_file() for key in LEGACY_KEYS)
print("Exact bundle exclusion, archive drift rejection, and dynamic upload passed")
PYTHON
echo 'Synthetic PG16 to PG18, file bytes, and fail-closed checks passed'
