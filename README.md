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
