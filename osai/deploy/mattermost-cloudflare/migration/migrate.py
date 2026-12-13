#!/usr/bin/env python3
"""Compare a PostgreSQL snapshot and its restored Mattermost files privately."""
import argparse
import hashlib
import json
import os
from pathlib import Path, PurePosixPath
import re
import stat
import subprocess
import tarfile
import sys
import tempfile

WITNESS = r"""
SET LOCAL timezone = 'UTC';
SET LOCAL datestyle = 'ISO, YMD';
SET LOCAL intervalstyle = 'postgres';
SET LOCAL extra_float_digits = 3;
SELECT format($q$SELECT json_build_array(%L, count(*),
  encode(sha256(convert_to(coalesce(string_agg(
    encode(sha256(convert_to(to_jsonb(t)::text, 'UTF8')), 'hex'), ''
    ORDER BY to_jsonb(t)::text COLLATE "C"), ''), 'UTF8')), 'hex'))
  FROM %I.%I t$q$, schemaname || '.' || tablename, schemaname, tablename)
FROM pg_tables
WHERE schemaname NOT IN ('pg_catalog', 'information_schema')
  AND left(schemaname, 3) <> 'pg_'
ORDER BY schemaname COLLATE "C", tablename COLLATE "C"
\gexec
"""
REFERENCES = """
SELECT json_build_array(path, thumbnailpath, previewpath, deleteat = 0)
FROM public.fileinfo ORDER BY id COLLATE "C";
"""
PSQL = ("psql", "-XAtq", "-w", "-v", "ON_ERROR_STOP=1")
LEGACY_BUNDLES = {
    "org.osaidefense.sso": 7_061_327,
    "org.osaidefense.public-reader": 7_124_541,
}
LEGACY_KEYS = {f"plugins/{plugin}.tar.gz": plugin for plugin in LEGACY_BUNDLES}



def command(*args, **kwargs):
    return subprocess.run(args, stderr=subprocess.DEVNULL, check=True, **kwargs)


def query(prefix, sql):
    result = command(*prefix, *PSQL, input=sql.encode(), stdout=subprocess.PIPE)
    return [json.loads(line) for line in result.stdout.splitlines()]


def capture(directory, prefix):
    with subprocess.Popen(
        [*prefix, *PSQL], stdin=subprocess.PIPE, stdout=subprocess.PIPE,
        stderr=subprocess.DEVNULL, text=True,
    ) as holder:
        try:
            holder.stdin.write(
                "BEGIN ISOLATION LEVEL REPEATABLE READ READ ONLY;\n"
                "SELECT pg_export_snapshot();\n"
            )
            holder.stdin.flush()
            snapshot = holder.stdout.readline().strip()
            if not re.fullmatch(r"[0-9A-Fa-f]+-[0-9A-Fa-f]+-[0-9]+", snapshot):
                raise ValueError("could not export database snapshot")
            begin = (
                "BEGIN ISOLATION LEVEL REPEATABLE READ READ ONLY;\n"
                f"SET TRANSACTION SNAPSHOT '{snapshot}';\n"
            )
            sequence_count = query(prefix, begin + """
                SELECT count(*) FROM pg_sequences
                WHERE schemaname NOT IN ('pg_catalog', 'information_schema');
                COMMIT;
            """)
            if sequence_count != [0]:
                raise ValueError("source has sequences that need an explicit state check")
            with (directory / "db.dump").open("xb") as dump:
                command(*prefix, "pg_dump", "-w", "-Fc", "--snapshot", snapshot,
                        stdout=dump)
            witness = query(prefix, begin + WITNESS + REFERENCES + "\nCOMMIT;")
            with (directory / "witness.json").open("x") as output:
                json.dump(witness, output)
        finally:
            holder.stdin.close()
        if holder.wait():
            raise ValueError("database snapshot holder failed")


def verify_db(directory, prefix):
    original = json.loads((directory / "witness.json").read_text())
    restored = query(prefix, "BEGIN ISOLATION LEVEL REPEATABLE READ READ ONLY;\n"
                     + WITNESS + REFERENCES + "\nCOMMIT;")
    if restored != original:
        raise ValueError("restored database row fingerprints differ")


def manifest(root):
    if not root.is_dir() or root.is_symlink():
        raise ValueError("invalid file root")
    records = {}
    for parent, directories, files in os.walk(root, onerror=raise_error):
        for name in directories + files:
            path = Path(parent) / name
            mode = path.lstat().st_mode
            if stat.S_ISDIR(mode):
                continue
            if not stat.S_ISREG(mode):
                raise ValueError("unexpected source or destination file type")
            key = path.relative_to(root).as_posix()
            with path.open("rb") as stream:
                records[key] = hashlib.file_digest(stream, "sha256").hexdigest()
    return records


def raise_error(error):
    raise error


def check_references(records, files):
    active_missing = deleted_missing = derivative_missing = 0
    for original, thumb, preview, active in records:
        if original and original in files:
            pass
        elif active:
            active_missing += 1
        else:
            deleted_missing += 1
        if active:
            derivative_missing += sum(bool(key) and key not in files
                                      for key in (thumb, preview))
    if active_missing:
        raise ValueError(f"{active_missing} active attachments lack original bytes")
    return deleted_missing, derivative_missing



def verify_files(directory, source, destination):
    if source != destination:
        raise ValueError("file key sets or SHA-256 values differ")
    records = [r for r in json.loads((directory / "witness.json").read_text())
               if len(r) == 4]
    deleted, derivatives = check_references(records, source)
    print(f"Verified files={len(source)} deleted_missing={deleted} "
          f"active_derivatives_missing={derivatives}")


def bundle_witness(root, files):
    keys = {key for key in files if key == "plugins" or key.startswith("plugins/")}
    if keys != LEGACY_KEYS.keys():
        raise ValueError("stored plugin inventory differs from the two approved archives")
    witness = {}
    for key, plugin in LEGACY_KEYS.items():
        path = root / key
        size = path.stat().st_size
        if size != LEGACY_BUNDLES[plugin]:
            raise ValueError("stored plugin bundle size changed")
        try:
            with tarfile.open(path, "r:gz") as archive:
                metadata = [entry for entry in archive
                            if PurePosixPath(entry.name).name == "plugin.json"
                            and len(PurePosixPath(entry.name).parts) <= 2]
                if len(metadata) != 1 or not metadata[0].isfile() or metadata[0].size > 65536:
                    raise ValueError("stored plugin bundle metadata differs")
                with archive.extractfile(metadata[0]) as stream:
                    plugin_id = json.load(stream).get("id")
        except (tarfile.TarError, EOFError, AttributeError):
            raise ValueError("stored plugin bundle metadata could not be verified") from None
        if plugin_id != plugin:
            raise ValueError("stored plugin bundle ID differs")
        witness[key] = {"size": size, "sha256": files[key]}
    return witness


def transfer_files(root, files, witness_path):
    if witness_path is None:
        if any(key == "plugins" or key.startswith("plugins/") for key in files):
            raise ValueError("stored plugin bundles require the approved private witness")
        return files, []
    if not stat.S_ISREG(witness_path.lstat().st_mode) or witness_path.stat().st_mode & 0o077:
        raise ValueError("stored plugin witness must be a private regular file")
    approved = json.loads(witness_path.read_text())
    if approved != bundle_witness(root, files):
        raise ValueError("stored plugin bundle hashes differ from the approved snapshot")
    return ({key: digest for key, digest in files.items() if key not in LEGACY_KEYS},
            [arg for key in LEGACY_KEYS for arg in ("--exclude", key)])


def transfer(directory, root, witness_path):
    bucket = "osaid-mattermost-uploads"
    endpoint = os.environ.get("OSAI_MM_MIGRATION_R2_ENDPOINT")
    if not endpoint or not re.fullmatch(
        r"https://[a-f0-9]{32}\.r2\.cloudflarestorage\.com", endpoint
    ):
        raise ValueError("invalid R2 account endpoint")
    full_source = manifest(root)
    source, exclusions = transfer_files(root, full_source, witness_path)
    records = [r for r in json.loads((directory / "witness.json").read_text())
               if len(r) == 4]
    check_references(records, source)
    aws = ("aws", "--no-cli-pager", "--no-cli-auto-prompt", "--endpoint-url", endpoint)

    def keys():
        result = command(*aws, "s3api", "list-objects-v2", "--bucket", bucket,
                         "--query", "Contents || `[]`", "--output", "json",
                         stdout=subprocess.PIPE)
        entries = json.loads(result.stdout)
        if not isinstance(entries, list):
            raise ValueError("R2 inventory did not return an array")
        return {entry["Key"] for entry in entries}

    if keys() - source.keys():
        raise ValueError("destination bucket contains extra keys; review privately before removal")
    uri = f"s3://{bucket}/"
    command(*aws, "s3", "cp", str(root), uri, "--recursive", "--no-follow-symlinks",
            "--only-show-errors", *exclusions, stdout=subprocess.DEVNULL)
    if keys() != source.keys():
        raise ValueError("uploaded R2 key set differs")
    with tempfile.TemporaryDirectory(dir=directory) as copied:
        command(*aws, "s3", "cp", uri, copied, "--recursive", "--only-show-errors",
                stdout=subprocess.DEVNULL)
        verify_files(directory, source, manifest(Path(copied)))
    if full_source != manifest(root):
        raise ValueError("staged source files changed during transfer")


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("action", choices=("capture", "restore", "verify-db", "verify-files", "transfer-r2"))
    parser.add_argument("directory", type=Path)
    parser.add_argument("--db-wrapper", help="private executable accepting psql, pg_dump or pg_restore")
    parser.add_argument("--bundle-witness", type=Path)
    parser.add_argument("--target-db")
    parser.add_argument("--target-role")
    parser.add_argument("--source-files", type=Path)
    parser.add_argument("--destination-files", type=Path)
    args = parser.parse_args()
    directory = args.directory
    if not directory.is_dir() or directory.is_symlink() or (directory.stat().st_mode & 0o077
            or directory.stat().st_uid != os.geteuid()):
        raise ValueError("migration staging directory must be private")
    prefix = [args.db_wrapper] if args.db_wrapper else []
    if args.action == "capture":
        capture(directory, prefix)
    elif args.action in {"restore", "verify-db"}:
        os.environ["PGSERVICE"] = "mm_migration"
        if not args.target_db or not args.target_role:
            raise ValueError("expected target database and role are required")
        identity = query(prefix, """
            SELECT json_build_array(current_database(), current_user,
              NOT pg_is_in_recovery(),
              NOT EXISTS (
                SELECT FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
                WHERE n.nspname NOT IN ('pg_catalog', 'information_schema')
                  AND left(n.nspname, 3) <> 'pg_'
                  AND NOT (n.nspname = 'pscale_extensions' AND c.relkind = 'v'
                    AND c.relowner <> current_user::regrole
                    AND NOT has_table_privilege(c.oid, 'SELECT'))
              )
            );
        """)
        if len(identity) != 1 or identity[0][:3] != [args.target_db, args.target_role, True]:
            raise ValueError("target database, role or primary check failed")
        compatibility = query(prefix, """
            SELECT to_json(EXISTS (
              SELECT FROM pg_extension WHERE extname = 'plpgsql' AND extversion = '1.0'
            ));
        """)
        if compatibility != [True]:
            raise ValueError("target lacks incumbent plpgsql 1.0")
        if args.action == "restore":
            if not identity[0][3]:
                raise ValueError("restore target is not empty")
            with (directory / "db.dump").open("rb") as dump:
                command(*prefix, "pg_restore", "-w", "--dbname", "service=mm_migration",
                        "--no-owner", "--no-acl", "--exit-on-error", "--single-transaction",
                        stdin=dump, stdout=subprocess.DEVNULL)
        verify_db(directory, prefix)
    elif args.action == "verify-files":
        verify_files(directory, manifest(args.source_files), manifest(args.destination_files))
    else:
        transfer(directory, args.source_files, args.bundle_witness)
    print(f"{args.action}: passed")


if __name__ == "__main__":
    os.umask(0o077)
    try:
        main()
    except subprocess.CalledProcessError:
        sys.exit("Migration client failed. Inspect only in the protected operator session.")
    except OSError:
        sys.exit("Migration private I/O failed.")
    except ValueError as error:
        if type(error) is not ValueError:
            sys.exit("Migration verification could not parse private evidence.")
        sys.exit(str(error))
