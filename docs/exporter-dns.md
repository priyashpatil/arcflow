# Name outside services

With `--collector.dns`, the exporter labels each outbound public peer with
the domain the host looked it up by, so the map shows `amazonaws.com` or
`github.com`, grouped by organization, where it would show one `Internet`
node. It follows the
lookups in systemd-resolved, so it needs a host that resolves through it
(`resolvectl status` answers), and server v0.1.22 or later. Containers on
Docker's bridge networks resolve through the host's resolved too. Set up
the exporter first, as in [exporter.md](exporter.md).

resolved shares its lookups only with root, so a small relay that systemd
ships, `systemd-socket-proxyd`, hands them to one group; it works on every
systemd version. From systemd 257 a polkit rule can do it instead. The
exporter keeps only the names of public addresses its host connects to.

## Set it up

1. Create the group:

   ```sh
   sudo groupadd --system arcflow-dns
   ```

2. Save the relay's socket as
   `/etc/systemd/system/arcflow-resolve-relay.socket`:

   ```ini
   [Socket]
   ListenStream=/run/arcflow-exporter/resolve-monitor
   SocketGroup=arcflow-dns
   SocketMode=0660

   [Install]
   WantedBy=sockets.target
   ```

3. Save the relay as `/etc/systemd/system/arcflow-resolve-relay.service`.
   It runs as root with only the capability to open resolved's socket, and
   no network:

   ```ini
   [Service]
   ExecStart=/usr/lib/systemd/systemd-socket-proxyd /run/systemd/resolve/io.systemd.Resolve.Monitor
   CapabilityBoundingSet=CAP_DAC_OVERRIDE
   NoNewPrivileges=yes
   PrivateNetwork=yes
   ProtectSystem=strict
   ProtectHome=yes
   ```

4. Give the exporter the group and the flags:
   - For the unit, add `SupplementaryGroups=arcflow-dns` under `[Service]`,
     and append to its `ExecStart`:
     `--collector.dns --collector.dns.socket=/run/arcflow-exporter/resolve-monitor`.
   - For the container, add `-v /run/arcflow-exporter:/run/arcflow-exporter`
     before the image, and the same two flags after it.

5. Start the relay and restart the exporter:

   ```sh
   sudo systemctl daemon-reload
   sudo systemctl enable --now arcflow-resolve-relay.socket
   sudo systemctl restart arcflow-exporter
   ```

Check: once the host connects out, the names it used show, and the log has
no `No DNS names` warning after its start.

```sh
curl -fsS 10.0.0.5:9810/metrics | grep arcflow_peer_name
journalctl -u arcflow-exporter | grep 'DNS names'
```

## Or allow it with polkit, from systemd 257

From systemd 257 (`systemctl --version`), resolved asks polkit instead, so
a rule can let the exporter's user in without the relay.

1. Save this as `/etc/polkit-1/rules.d/50-arcflow-exporter.rules`:

   ```js
   polkit.addRule(function (action, subject) {
       if ((action.id == "org.freedesktop.resolve1.subscribe-query-results" ||
            action.id == "org.freedesktop.resolve1.dump-cache") &&
           subject.user == "arcflow-exporter") {
           return polkit.Result.YES;
       }
   });
   ```

2. Append `--collector.dns` to the exporter unit's `ExecStart`, and
   restart it:

   ```sh
   sudo systemctl daemon-reload
   sudo systemctl restart arcflow-exporter
   ```

Check: the same as above, and `getent passwd arcflow-exporter` names the
user while the exporter runs; if not, install `libnss-systemd`, which lets
polkit resolve the unit's dynamic user.

## Troubleshooting

- **The log says `No DNS names` with `permission denied`**: the exporter is
  not in `arcflow-dns`, or the relay's socket is not running; check
  `systemctl status arcflow-resolve-relay.socket`.
- **It says `No DNS names` and then `DNS names flowing again`**: resolved
  restarted; the exporter reconnects on its own.
- **Peers stay unnamed**: the application resolves on its own, not through
  resolved, such as with DNS over HTTPS, or the host's `/etc/resolv.conf`
  does not point at `127.0.0.53`.
