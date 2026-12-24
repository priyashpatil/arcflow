# Show where clients come in

The map draws clients from outside your networks on the left, one node per
kind, and marks each service they reach as an entry point with its ports.
The server sorts them on its own: public addresses are Internet clients,
and addresses in `100.64.0.0/10` or on a host's tunnel interface subnet
(`wg*`, `wt*`, `tun*`, `tailscale*`, `zt*`, `nebula*`) are VPN clients.

`--peer.fold` does it on the exporter instead, so client addresses never
leave the host:

- it publishes the matching clients as one named peer, such as
  `clients/vpn-clients`;
- it also covers the flows a gateway forwards from them to other hosts.

`vpn-clients` and `internet-clients` join the VPN and Internet clients
nodes; any other name gets a node of its own. It needs server v0.1.32 or
later. Set up the exporter first, as in [exporter.md](exporter.md).

## Fold a gateway's VPN clients

1. Add the rule to the gateway's exporter arguments, with its tunnel
   interface, or the clients' range as a CIDR:

   ```sh
   arcflow-exporter --network=prod --web.listen-address=10.0.0.5:9810 \
     --peer.fold=vpn-clients=100.64.0.0/10,interface:tailscale0
   ```

   A rule is `<name>=` followed by any of:
   - CIDRs: the client's address is in one of them;
   - `interface:<name>`: the address is on one of that interface's subnets;
   - `port:<port or range>`: the local port the client reaches is one of
     these; this limits the rule.

   Repeat the flag for more rules; the first match wins. Folded clients
   publish no address, so `--filter.address-include` and
   `--filter.address-exclude` don't drop them. A tunnel that gives its
   interface a /32, as Tailscale does, needs the CIDR.

2. Keep `--collector.conntrack` on, the default. It reports what the
   gateway forwards from folded clients to private addresses, such as a
   VPN routing peer's traffic to an app host. Forwarded traffic to public
   addresses or to other clients is never published.

3. Set `--filter.address-include` to your own ranges, such as
   `--filter.address-include=10.0.0.0/8`: a router forwards clients to
   private addresses outside your networks too, such as a customer's LAN.

4. Turn on conntrack accounting, or forwarded flows count no bytes; the
   exporter warns at startup when it is off:

   ```sh
   echo net.netfilter.nf_conntrack_acct=1 | sudo tee /etc/sysctl.d/90-conntrack-acct.conf
   sudo sysctl -p /etc/sysctl.d/90-conntrack-acct.conf
   ```

5. Restart the exporter.

Check: the gateway publishes the group and none of its members' addresses.

```sh
curl -fsS 10.0.0.5:9810/metrics | grep -c 'clients/vpn-clients'
curl -fsS 10.0.0.5:9810/metrics | grep -c 'peer="100\.'
```

The first count is above 0 once a client connects; the second is 0. On the
map, "VPN clients" sits left of the network, and the services they reach
show an entry badge with the port. Traffic the gateway forwards runs
through it, marked forwarded, and its badge says "routes".

## Troubleshooting

- **Clients reach a host behind the gateway but show at the gateway only**:
  the gateway masquerades them; keep conntrack on there, so the forwarded
  flows show.
- **A VPN's own port, such as WireGuard's 51820, shows Internet clients**:
  devices reach it over the internet. Fold it with
  `--peer.fold=vpn-clients=0.0.0.0/0,::/0,port:51820` or drop it with
  `--filter.port-exclude=53,51820`.
- **Forwarded flows show no traffic**: conntrack accounting is off; see
  step 4.
