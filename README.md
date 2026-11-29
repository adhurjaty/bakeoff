# Bakeoff

Live voting for the annual holiday bakeoff. Go backend (standard library only), plain HTML/JS frontend.

## Run locally

```sh
HOST_PIN=dev go run .     # http://localhost:8080
go test -race ./...
```

| Variable | Default | Meaning |
|---|---|---|
| `PORT` | `8080` | Port to listen on. |
| `DATA_DIR` | `./data` (`/data` in Docker) | Where saved state goes. |
| `HOST_PIN` | none | Secret for host controls. If it isn't set, host routes are disabled. |

## Voters

There is no login. The first request from a browser gets an anonymous device ID in a cookie (`bakeoff_device`: 16 random bytes, HttpOnly, SameSite=Lax, one year, Secure when the request came over HTTPS). Later requests carry it back, so a voter who leaves and returns keeps their ballot. A missing or malformed cookie is replaced with a new ID. `GET /healthz` doesn't set a cookie.

## Deploy

Coolify on the Hetzner server builds the `Dockerfile` from `main` of the public GitHub repo and serves it behind its Caddy proxy (TLS through Let's Encrypt) at `https://bakeoff.5.78.111.152.sslip.io`. The container listens on port `8080`. It is the `bakeoff` application in Coolify's `bakeoff` project.

Production settings in Coolify, matching pulse-check:

- **Persistent storage** `bakeoff-data` mounted at `/data`, so state survives restarts and redeploys.
- **`HOST_PIN`** environment variable. The local copy is in `~/.config/bakeoff/host-pin`.
- **Consistent container name** turned on, so Coolify stops the old container before starting the new one. Without it, two copies would serve and write the state file at the same time during a deploy.
- **Auto deploy** turned off, so a push can't restart the app during the contest.
- **Force HTTPS** turned on. Plain HTTP redirects to HTTPS, so the device cookie is always `Secure`.

To deploy, use the Coolify UI or its API. The Coolify dashboard isn't exposed publicly, so tunnel to it first:

```sh
ssh -fN -L 18000:localhost:8000 hetzner
curl -X POST -H "Authorization: Bearer $(cat ~/.config/coolify/token)" \
  "http://localhost:18000/api/v1/deploy?uuid=sxgi8pyqtptwoswfeonq5irl"
```
