# peebleBattery

Tiny Go server that receives battery callbacks from the
[BatteryCallback](https://github.com/StefanBauwens/BatteryCallback) Pebble
watchapp and emails an alert at the **20%** and **80%** thresholds.

The Pebble app POSTs JSON to a configurable URL:

```json
{"charge_percent":30,"is_charging":false,"is_plugged":false}
```

This server listens on `POST /battery`. The watch only POSTs on status changes,
so it may never report *exactly* 20% or 80%. Instead the server keeps the most
recent reading and re-evaluates it on a timer, emailing a **reminder** while the
battery sits in a threshold band:

- **≤ 20% and NOT charging** → "Pebble low battery", repeated **every 1 hour**
- **≥ 80% and charging** → "Pebble charged", repeated **every 10 minutes**

Leaving a band resets that band's timer, so the next time it's entered the alert
fires promptly again. A background ticker drives the cadence; each incoming
callback also re-evaluates immediately so a fresh reading acts without delay.

Mail goes to whatever `MAIL_TO` is set to (e.g. an email→push bridge address)
from `MAIL_FROM`, via Gmail SMTP (587 STARTTLS). The mail identity and password
are supplied at runtime via env / a Kubernetes Secret — never hard-coded.

## Endpoints

| Method | Path       | Purpose                          |
|--------|------------|----------------------------------|
| POST   | `/battery` | Battery callback (JSON body)     |
| GET    | `/healthz` | Liveness/readiness probe         |

## Config (env)

| Var             | Default                   |
|-----------------|---------------------------|
| `PORT`          | `8080`                    |
| `HIGH_INTERVAL` | `10m` (charged reminder)  |
| `LOW_INTERVAL`  | `1h` (low reminder)       |
| `TICK`          | `1m` (re-eval cadence)    |
| `SMTP_HOST`     | `smtp.gmail.com`          |
| `SMTP_PORT`     | `587`                     |
| `SMTP_USER`     | *(unset → email skipped)* |
| `SMTP_PASSWORD` | *(unset)*                 |
| `MAIL_FROM`     | *(unset → uses `SMTP_USER`)* |
| `MAIL_TO`       | *(unset → email skipped)* |

## Run locally

```bash
go run .
curl -X POST localhost:8080/battery \
  -d '{"charge_percent":20,"is_charging":false,"is_plugged":false}'
```

## Deploy (homelab k8s, MetalLB)

Service is a MetalLB LoadBalancer at **192.168.50.53** (port 80 → 8080), so the
watch posts to `http://192.168.50.53/battery`. Namespace `peeble-battery`.

```bash
# 1) Build + push to the local registry
TAG=0.2.0
docker build -t 192.168.50.20:5000/peeblebattery:$TAG .
docker push      192.168.50.20:5000/peeblebattery:$TAG

# 2) Create the SMTP secret (mail identity + app password — see secret.example.yaml)
kubectl create namespace peeble-battery --dry-run=client -o yaml | kubectl apply -f -
kubectl create secret generic peeble-battery-smtp -n peeble-battery \
  --from-literal=SMTP_USER="you@gmail.com" \
  --from-literal=SMTP_PASSWORD="your-gmail-app-password" \
  --from-literal=MAIL_FROM="you@gmail.com" \
  --from-literal=MAIL_TO="alerts-destination@example.net" \
  --dry-run=client -o yaml | kubectl apply -f -

# 3) Apply
kubectl apply -f k8s/deployment.yaml
kubectl rollout status deployment/peeble-battery -n peeble-battery --timeout=60s
```

Then set the BatteryCallback watchapp endpoint to
`http://192.168.50.53/battery` (include `http://` — the app times out without it).

## Smoke test against the deployed service

```bash
curl -X POST http://192.168.50.53/battery \
  -d '{"charge_percent":20,"is_charging":false,"is_plugged":false}'
# -> check the MAIL_TO destination for the alert
```
