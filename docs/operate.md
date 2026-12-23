# Operate ArcFlow

Upgrade, back up, and rotate the secrets key of a server set up with
[deploy.md](deploy.md). Commands run in its `arcflow` folder.

## Upgrade

1. Pull the new image, check that ArcFlow's release workflow built it, and
   restart; migrations run on start. The check needs the GitHub CLI:

   ```sh
   docker compose pull arcflow
   gh attestation verify oci://ghcr.io/priyashpatil/arcflow:0.1 --repo priyashpatil/arcflow
   docker compose up -d
   ```

Check: **Settings**, under the menu, shows the new version under **About**.
The `0.1` tag follows patch releases; change the tag in `compose.yaml` for a
new minor version.

## Back up and restore

1. Back up the database; ArcFlow keeps no other state:

   ```sh
   docker compose exec -T db pg_dump -U arcflow -Fc arcflow > arcflow.dump
   ```

2. Keep the secrets key safe apart from the dump: its stored credentials
   need the key in use when it was taken, even after a rotation.
3. To restore, stop ArcFlow, load the dump, and start it again:

   ```sh
   docker compose stop arcflow
   docker compose exec -T db pg_restore -U arcflow -d arcflow --clean --if-exists < arcflow.dump
   docker compose start arcflow
   ```

Check: the map and **Datasources** show what they held before.

## Rotate the secrets key

1. In `arcflow.env`, rename `ARCFLOW_SECRETS_KEY` to
   `ARCFLOW_SECRETS_PREVIOUS_KEY`, add a new key, and restart:

   ```sh
   sed -i 's/^ARCFLOW_SECRETS_KEY=/ARCFLOW_SECRETS_PREVIOUS_KEY=/' arcflow.env
   echo "ARCFLOW_SECRETS_KEY=$(openssl rand -base64 32)" >> arcflow.env
   docker compose up -d
   ```

2. Once the log shows `rewrapped secrets onto the current key`, remove the
   `ARCFLOW_SECRETS_PREVIOUS_KEY` line and run `docker compose up -d` again.

Check: **Test saved connection** on each datasource still succeeds.
