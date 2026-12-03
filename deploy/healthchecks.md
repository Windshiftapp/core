# Healthchecks

Run `windshift healthcheck` to probe the internal listener's `/readyz` endpoint.
The command exits successfully only when the endpoint returns HTTP 200; an
unready database makes it fail. Unreachable attachment storage (for example an
S3 outage) is reported as `degraded` but keeps `/readyz` at HTTP 200, so the
instance stays in rotation and can still serve requests.

The default target is `http://127.0.0.1:${PORT:-8080}/readyz`. Set
`WINDSHIFT_CONTEXT_PATH` for prefixed deployments; for example, `/windshift`
changes the path to `/windshift/readyz`. Set `HOST` when the server binds to a
specific address: a non-wildcard host is dialed directly, while a wildcard host
(`0.0.0.0` or `::`) still resolves to loopback. The public `BASE_URL` is not
used: plain HTTP and reverse-proxy TLS deployments probe loopback HTTP
directly. See [`bind-address.md`](bind-address.md) for the bind flag, its
environment equivalent, and loopback/VPN examples.

## Direct TLS

Set **both** `TLS_CERT` and `TLS_KEY` in the server and healthcheck environment
when Windshift itself serves HTTPS. These variables also configure the server's
TLS listener, so the built-in container healthcheck uses the same protocol:

```sh
export PORT=8443
export TLS_CERT=/run/secrets/windshift-cert.pem
export TLS_KEY=/run/secrets/windshift-key.pem
windshift healthcheck
```

The healthcheck connects to the resolved internal address over HTTPS and pins
the first certificate in `TLS_CERT`. The presented leaf must match exactly, even
if its public hostname does not match the dialed address. Certificate chains and
key-before-certificate PEM bundles are supported. Verification is not disabled
for other HTTP clients.

If the server uses `--tls-cert`/`--tls-key` flags instead, provide the equivalent
environment variables to the healthcheck too; it does not read the server's
command-line flags. Do not set these variables for TLS terminated only at a
reverse proxy.

## Explicit target

An optional argument replaces the default URL, including its path:

```sh
windshift healthcheck http://127.0.0.1:8080/windshift/readyz
```

Use it whenever the server was started with `--host`/`--port` flags only: the
healthcheck is a separate process and does not read the server's command-line
flags. With direct-TLS environment variables, the configured certificate pin
still applies. Without them, HTTPS targets use normal system certificate
verification.
