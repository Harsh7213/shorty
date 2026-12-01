#!/usr/bin/env bash
# Usage (works from any directory):
#   ./deploy.sh up        build images, deploy everything
#   ./deploy.sh dev       build, deploy, and watch local source files for changes
#   ./deploy.sh forward   expose app on localhost (Ctrl+C to stop)
#   ./deploy.sh down      delete the namespace (and all data)
set -euo pipefail

NS=shorty
frontend_port_forward_pid=
backend_port_forward_pid=
mailpit_port_forward_pid=
# Resolve paths from this script's location, so folder name/depth and current directory don't matter.
# DIR  = folder containing this script and the manifests (e.g. <repo>/k8s or <repo>/k8s/minikube)
# ROOT = nearest parent folder that contains backend/ and web/ (the repo root)
DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT="$DIR"
while [ ! -d "$ROOT/backend" ] || [ ! -d "$ROOT/web" ]; do
  [ "$ROOT" = "/" ] && { echo "Could not find repo root (a folder containing backend/ and web/) above $DIR"; exit 1; }
  ROOT="$(dirname "$ROOT")"
done
cd "$ROOT"

prepare_cluster() {
  [ -f backend/.env ] || { echo "backend/.env not found. Create it from the example file in backend/ first."; exit 1; }

  minikube status >/dev/null 2>&1 || minikube start
  kubectl apply -f "$DIR/namespace.yaml"

  # Dev-only credentials; created once so the Postgres volume password stays valid
  if ! kubectl -n "$NS" get secret shorty-secrets >/dev/null 2>&1; then
    kubectl -n "$NS" create secret generic shorty-secrets \
      --from-literal=POSTGRES_PASSWORD="$(openssl rand -hex 16)" \
      --from-literal=RABBITMQ_PASSWORD="$(openssl rand -hex 16)"
  fi

  # Load backend/.env as-is (JWT_SECRET, sender address, ...)
  kubectl -n "$NS" create secret generic backend-env \
    --from-env-file=backend/.env --dry-run=client -o yaml | kubectl apply -f -

  # nginx config for Kubernetes: needs the cluster DNS IP in place of Docker's 127.0.0.11
  DNS_IP="$(kubectl -n kube-system get svc kube-dns -o jsonpath='{.spec.clusterIP}')"
  [ -n "$DNS_IP" ] || { echo "Could not detect kube-dns service IP"; exit 1; }
  NGINX_TMP="$(mktemp -d)"
  sed "s/__KUBE_DNS__/$DNS_IP/" "$DIR/nginx-default.conf" > "$NGINX_TMP/default.conf"
  kubectl -n "$NS" create configmap frontend-nginx \
    --from-file=default.conf="$NGINX_TMP/default.conf" --dry-run=client -o yaml | kubectl apply -f -
  rm -rf "$NGINX_TMP"
}

build_images() {
  minikube image build -t shorty-backend:local -f backend/Dockerfile .
  minikube image build -t shorty-frontend:local -f web/Dockerfile .
}

deploy_images() {
  kubectl apply -k "$DIR"
  kubectl -n "$NS" rollout restart deploy/backend deploy/frontend
  kubectl -n "$NS" rollout status deploy/backend --timeout=180s
  kubectl -n "$NS" rollout status deploy/frontend --timeout=60s
}

source_fingerprint() {
  case "$1" in
    backend)
      {
        find backend -type f ! -name '.env*' -exec cksum {} +
        cksum .dockerignore backend/Dockerfile
      }
      ;;
    frontend)
      {
        find web -type d \( -name node_modules -o -name dist \) -prune -o \
          -type f -exec cksum {} +
        cksum .dockerignore web/Dockerfile
      }
      ;;
    *)
      echo "Unknown source set: $1" >&2
      return 1
      ;;
  esac | LC_ALL=C sort | cksum | awk '{print $1 ":" $2}'
}

start_port_forward() {
  local service="$1" mapping="$2"
  kubectl -n "$NS" port-forward "svc/$service" "$mapping" &
  case "$service" in
    frontend) frontend_port_forward_pid=$! ;;
    backend) backend_port_forward_pid=$! ;;
    mailpit) mailpit_port_forward_pid=$! ;;
    *)
      echo "Unknown port-forward service: $service" >&2
      return 1
      ;;
  esac
}

ensure_port_forward() {
  local service="$1" mapping="$2" pid="$3"
  if jobs -pr | grep -Fxq "$pid"; then
    return
  fi

  wait "$pid" 2>/dev/null || true
  echo "$service port-forward stopped; reconnecting..."
  sleep 1
  start_port_forward "$service" "$mapping"
}

ensure_dev_port_forwards() {
  ensure_port_forward frontend 8081:80 "$frontend_port_forward_pid"
  ensure_port_forward backend 8080:8080 "$backend_port_forward_pid"
  ensure_port_forward mailpit 8025:8025 "$mailpit_port_forward_pid"
}

watch_sources() {
  local backend_fingerprint frontend_fingerprint next_backend next_frontend
  backend_fingerprint="$(source_fingerprint backend)"
  frontend_fingerprint="$(source_fingerprint frontend)"
  echo "Watching backend/ and web/ for changes. Press Ctrl+C to stop."

  while sleep 1; do
    ensure_dev_port_forwards
    next_backend="$(source_fingerprint backend)"
    next_frontend="$(source_fingerprint frontend)"

    if [ "$next_backend" != "$backend_fingerprint" ]; then
      echo "Backend changed; rebuilding and restarting backend..."
      minikube image build -t shorty-backend:local -f backend/Dockerfile .
      kubectl -n "$NS" rollout restart deploy/backend
      kubectl -n "$NS" rollout status deploy/backend --timeout=180s
      backend_fingerprint="$next_backend"
    fi

    if [ "$next_frontend" != "$frontend_fingerprint" ]; then
      echo "Frontend changed; rebuilding and restarting frontend..."
      minikube image build -t shorty-frontend:local -f web/Dockerfile .
      kubectl -n "$NS" rollout restart deploy/frontend
      kubectl -n "$NS" rollout status deploy/frontend --timeout=60s
      frontend_fingerprint="$next_frontend"
    fi
  done
}

stop_dev_port_forwards() {
  local pid
  for pid in "$frontend_port_forward_pid" "$backend_port_forward_pid" "$mailpit_port_forward_pid"; do
    [ -n "$pid" ] || continue
    kill "$pid" 2>/dev/null || true
    wait "$pid" 2>/dev/null || true
  done
}

case "${1:-up}" in
  up)
    prepare_cluster
    build_images
    deploy_images

    echo
    echo "Ready. Run: $DIR/deploy.sh forward"
    ;;
  dev)
    prepare_cluster
    build_images
    deploy_images

    trap stop_dev_port_forwards EXIT
    trap 'exit 130' INT
    trap 'exit 143' TERM
    start_port_forward frontend 8081:80
    start_port_forward backend 8080:8080
    start_port_forward mailpit 8025:8025
    echo "Frontend:  http://localhost:8081"
    echo "API/docs:  http://localhost:8080/swagger/index.html"
    echo "Mailpit:   http://localhost:8025"
    watch_sources
    ;;
  forward)
    trap stop_dev_port_forwards EXIT
    trap 'exit 130' INT
    trap 'exit 143' TERM
    start_port_forward frontend 8081:80
    start_port_forward backend 8080:8080
    start_port_forward mailpit 8025:8025
    echo "Frontend:  http://localhost:8081"
    echo "API/docs:  http://localhost:8080/swagger/index.html"
    echo "Mailpit:   http://localhost:8025"
    while sleep 1; do
      ensure_dev_port_forwards
    done
    ;;
  down)
    kubectl delete namespace "$NS"
    ;;
  *)
    echo "usage: $0 {up|dev|forward|down}"; exit 1 ;;
esac