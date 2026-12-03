# Listener bind address

By default Windshift listens on every network interface (`:PORT`). Set `--host`
(or the `HOST` environment variable) to bind the shared HTTP/HTTPS listener to a
single address instead:

```sh
windshift --host 127.0.0.1 --port 8080   # loopback only
windshift --host 10.8.0.4 --port 8080    # VPN address only
windshift --host ::1 --port 8080         # IPv6 loopback
```

The flag is opt-in: omitting it preserves the wildcard bind. Port `0` still
works (the OS picks a free port). An address the host cannot assign fails
startup instead of silently widening the bind back to the wildcard. IPv6
literals are accepted with or without brackets (`::1` or `[::1]`), and a
scoped address such as `fe80::1%eth0` binds on that interface.

`HOST` is the environment equivalent for service and container deployments. The
built-in `healthcheck` and the SSH TUI resolve their target from the same
`HOST`/`PORT`/`WINDSHIFT_CONTEXT_PATH` values, so a deployment that starts from
environment variables probes and dials the right address automatically.

## What `--host` does and does not do

`--host` controls only which local interface accepts TCP connections. It is
independent of:

- `--base-url` / `BASE_URL` (the public URL browsers and links use),
- `--ssh-host` / `SSH_HOST` (the SSH TUI listener),
- allowed hosts/origins (`--allowed-hosts`, `--allowed-port`),
- authentication and forwarded-header trust (`--use-proxy`,
  `PROXY_TRUST_MODE`, `ADDITIONAL_PROXIES`),
- the insecure-HTTP policy (`--allow-insecure-http`).

Binding to a private address does **not** make the proxy in front of it trusted
and does **not** make a client trusted. Pair a private bind with the matching
`PROXY_TRUST_MODE`/`ADDITIONAL_PROXIES` configuration; see
[`proxy-trust.md`](proxy-trust.md).

## Healthcheck and SSH TUI target

Both in-process clients derive their target from the configured bind:

- A specific `HOST` (for example `10.8.0.4`, `127.0.0.1`, or `::1`) is dialed
  directly.
- An empty or wildcard `HOST` (`0.0.0.0`, `::`, or unset) is reached over
  loopback of the same IP family: `127.0.0.1` for IPv4/empty and `::1` for IPv6.

The context path and direct-TLS certificate pinning are unchanged. Both clients
disable the proxy environment (`HTTP_PROXY`/`HTTPS_PROXY`): the internal
listener is always dialed directly, so a non-loopback bind is never routed
through an outbound proxy.

The `healthcheck` command runs as a **separate process**, so it only knows the
address from its own environment. When the server was started with `--host`
and/or `--port` flags only, pass the target explicitly:

```sh
windshift healthcheck http://10.8.0.4:8080/readyz
windshift healthcheck https://10.8.0.4:8443/windshift/readyz
```

## Examples

### Loopback bind behind a same-host reverse proxy

Bind Windshift to loopback and let a reverse proxy on the same host own the
public port. Remote clients cannot reach the backend port directly, so they
cannot bypass proxy-enforced policy such as client certificates.

```sh
windshift --host 127.0.0.1 --port 8080 --use-proxy --proxy-trust-mode strict
```

The proxy connects from `127.0.0.1`, which strict mode already trusts, so
`ADDITIONAL_PROXIES` is unnecessary.

### VPN-only bind

Bind Windshift to the VPN interface so only VPN clients reach it directly. The
public proxy reaches the same address over the VPN.

```sh
windshift --host 10.8.0.4 --port 8080 --base-url https://windshift.example.com
```

With Docker, keep the in-container bind and the host-side publish distinct: the
container usually binds the wildcard (`HOST` unset) and the host-side
`BIND_ADDRESS` restricts where the published port is reachable.

```yaml
ports:
  - "10.8.0.4:8080:8080"   # host-side address (BIND_ADDRESS)
environment:
  - HOST=0.0.0.0           # in-container bind (default)
```
