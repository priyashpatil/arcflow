# Operate ArcFlow

Upgrade, back up, rotate the secrets key, and list datasources in a file
for a server set up with [deploy.md](deploy.md). Commands run in its
`arcflow` folder.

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

## List datasources in a file

ArcFlow applies the file on each start: it adds, changes, and deletes the
datasources the file set, and takes over one of the same name. Datasources
added in ArcFlow stay, and the file's can't be changed there until you
remove the setting.

1. In a folder `datasources`, save the token as `vm-token`, your CA as
   `ca.pem`, and this as `datasources.yaml`; its paths are relative to it:

   ```yaml
   datasources:
     - name: metrics
       kind: victoriametrics              # or prometheus
       url: https://vm.internal:8428
       auth: { type: bearer, token_file: vm-token }
       tls: { ca_file: ca.pem }           # also cert_file, key_file, skip_verify
       headers: { X-Scope-OrgID: prod }
       selector: 'job="arcflow-exporter"' # optional: only these series shape the map
       alert_selector: 'team="net"'       # optional: only these alerts show
       alerts_url: https://vmalert.internal:8880 # optional: alerts API with annotations
       poll_interval: 30s
   ```

   For basic auth, set `type: basic`, `username`, and `password_file`.
   Alert annotations come from `<alerts_url>/api/v1/alerts` (Prometheus,
   vmalert), by default the datasource URL; VictoriaMetrics serves it only
   with `-vmalert.proxyURL`. The datasource's auth, TLS, and headers go to
   `alerts_url` too, so give it `https://` when the datasource has it.
2. Let the container's user read it, mount it under `arcflow` in
   `compose.yaml`, add the setting to `arcflow.env`, and restart:

   ```sh
   chmod 600 datasources/* && sudo chown -R 65532 datasources
   # compose.yaml: volumes: ["./datasources:/etc/arcflow/datasources:ro"]
   echo ARCFLOW_DATASOURCES_FILE=/etc/arcflow/datasources/datasources.yaml >> arcflow.env
   docker compose up -d
   ```

Check: `docker compose logs arcflow` shows `applied the datasources file`.
A mistake in the file stops the server and names the entry at fault.
