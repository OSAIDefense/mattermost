# Incumbent Mattermost data move

Use this procedure from the reviewed clean fork `origin/main` after the migration operator and release owner explicitly authorize the step. The two application instances must never accept writes concurrently. The final destination is PlanetScale osaid-mm/main and the private R2 bucket `osaid-mattermost-uploads`. Set the app SiteURL to `https://mm.osaid.io` and preserve the identical `SqlSettings.AtRestEncryptKey`, supplied only through the approved protected secret mechanism. Verify key equality privately before starting the target.

The source is `osaichat-prod-db` and the `osaichat-prod-data` volume on the approved `ds@mgmweb.hopto.org` operator path. The current attachment driver is local with root `/mattermost/data/`. Keep its relative keys intact. Do not copy application logs, configurations or other mounted volumes. The reviewed signed image supplies the SSO and public-reader binaries. The incumbent data volume also contains an older uploaded bundle for each of those two plugin IDs. Keep those archives intact on the incumbent and exclude only those two exact keys from R2 so the target cannot load them from its file store before the signed image bundles.

## Rehearsal and staging

1. Run `bash fixture.sh` with the cached local pg16 and pg18 images. It uses synthetic records, two isolated DB instances and local file round-trip checks. It confirms that changed rows and bytes and a nonempty restore target stop the procedure. Verify actual TLS, runtime and R2 independently with the approved protected hosted synthetic fixture.
2. Keep the fixture database separate from production. After hosted acceptance, coordinate shutdown and connection count with the DB operator. The R2 test owner removes only their precisely identified synthetic fixture keys and confirms remaining inventory privately. Stop on any unknown key or nonempty production schema. Keep a cleanup checkpoint with identities, owner confirmation and counts only.
3. Use a protected operator host and approved private staging on memory-backed or encrypted storage, with mode 0700 and a fresh directory per attempt. Stream SSH output directly into its protected files or the verified extraction pipe. Never enable tracing, record raw client errors, show file paths below the attachment root, expose dump or witness files through logs or preview servers, or move protected data to chat workspace storage without explicit approval.
4. Use a protected libpq service file for `mm_migration` containing the verified osaid-mm branch endpoint, expected role `mattermost_app`, and `sslmode=verify-full`. Supply the password via a protected passfile. Before the freeze, confirm the expected branch, role and database, CA, empty target, connection budget and network access. Both restore and standalone verification select `mm_migration` explicitly and check database, role and primary status. Restore additionally requires the absence of non-catalog relations. Query `pg_extension` read-only on the authorized target before the freeze. The incumbent has only `plpgsql` 1.0 and zero sequences. Capture stops if sequences appear because PostgreSQL sequence state requires a separate check outside the table snapshot. The protected service file establishes endpoint identity. Use pg18 clients for the managed destination.
5. The R2 command pins the approved bucket name. Set `OSAI_MM_MIGRATION_R2_ENDPOINT` from the account endpoint in the trusted deployment map and use only that account's existing bucket-scoped credentials in the protected AWS profile. Confirm public access is disabled. A successful synthetic test is a checkpoint before touching the destination stores.

## Real-data rehearsal after explicit copy approval

Rehearse on an approved protected operator host with a fresh, network-isolated PG18 instance and private scratch on disabled-swap memory-backed storage or an encrypted ephemeral volume with an ephemeral key. Use separate disposable DB credentials, a dedicated staging directory and an empty disposable database. Do not start Mattermost. Keep the fixture, production PlanetScale database and R2 bucket out of this run.

Read the source with the snapshot wrapper while it remains live. Stage one private file archive, extract it as below, and run `verify-files` against a second local private copy to exercise the full verifier. Use the same libpq service name with the rehearsal instance's private socket or verified endpoint, and pass the rehearsal database and role to `restore` and `verify-db`. Record capture, transfer proxy, restore and verification durations separately. If files changed while the source was open, discard the attempt and retry only if authorized. The freeze will establish a coherent database and attachment state for the final copy. The local rehearsal measures data processing and source transport. Managed restore and R2 transport still require their own timing evidence.

Keep only timing, aggregate counts and pass/fail after the rehearsal. Tear down the disposable database and private storage, destroy the ephemeral key when applicable, and confirm cleanup before releasing the checkpoint.

## Final copy and decision

Close all writer ingress, including existing WebSockets. The operator stops the incumbent application and any jobs or direct DB writers, confirms they are stopped, and keeps PostgreSQL online for the dump. Keep the new runtime stopped with no public routes. Start the freeze clock once writers stop. Agree the rollback cutoff before starting.

Run the following on the approved host. `stage` is a fresh mode-0700 directory under the approved protected transfer location. Use Python 3.12 or later and AWS CLI v2. The source tar stream contains private file bytes.

```sh
set -eu
umask 077
python3 migrate.py capture "$stage" --db-wrapper "$PWD/source-db"
mkdir -m 700 "$stage/files"
./source-files --bundle-witness > "$stage/legacy-bundles.json"
./source-files > "$stage/files.tar"
python3 - "$stage" <<'PY'
from pathlib import Path
import sys
import tarfile

stage = Path(sys.argv[1])
try:
    with tarfile.open(stage / "files.tar", "r:") as archive:
        if any(not (entry.isfile() or entry.isdir()) for entry in archive.getmembers()):
            raise ValueError()
        archive.extractall(stage / "files", filter="data")
except (OSError, ValueError, tarfile.TarError):
    sys.exit("Protected attachment archive validation failed.")
PY
python3 migrate.py transfer-r2 "$stage" --source-files "$stage/files" \
  --bundle-witness "$stage/legacy-bundles.json"
python3 migrate.py restore "$stage" --target-db mattermost --target-role mattermost_app
```

The snapshot witness covers table counts, sorted row fingerprints and attachment references under the exact snapshot read by `pg_dump`. It includes users, posts, private memberships, sessions, OAuth rows and plugin KV without displaying their contents. The archive restores DDL and data in one transaction. File verification checks every relative key in both directions, downloads every object and checks full SHA-256 values, and rejects any active attachment missing its original bytes. Review any reported missing derivatives or deleted-file references privately with the incumbent operator before proceeding. The private bundle witness pins each exact legacy key, expected size and source SHA-256. Transfer rechecks the plugin IDs and pin values, refuses any other plugin file, and verifies all remaining keys including dynamically uploaded content. The observed launch baseline was six profile images and four brand images. Verify those classes and their app reads as well as both signed plugin versions and plugin KV behavior. R2 transfer overwrites source keys on retry and refuses unknown extras. If a DB restore has committed, re-run `verify-db` with the same target service, `--target-db mattermost --target-role mattermost_app`. A retry of the restore itself requires an explicitly reset empty target and an approved clean checkpoint.

Record stage times, counts and pass/fail only. Treat the full final copy duration as unmeasured pending approved rehearsal, and stay inside the agreed rollback cutoff. Bring up the target behind the private barrier and verify history, file readability, permission boundaries, media and the canonical origin against the already approved acceptance procedure. Keep the incumbent frozen until the release owner authorizes public admission.

If any checkpoint fails before admission, close the new runtime and restore the exact original ingress and incumbent writer. Both incumbent stores stay in place. After the new runtime takes user writes, close both ingresses and preserve both stores if rollback is needed. Resume a writer only after the owner approves reconciliation. Use the protected artifact retention and disposal procedure; preserve no artifacts in the repo.
