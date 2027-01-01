#!/bin/sh
# Tests some well-known servers with their default settings. Usage: run.sh path/to/graceful-shutdown-test
# The results are in the README. A lost request is a result here, not an error of this script.
gst=$1
cd "$(dirname "$0")" || exit 2
mkdir -p /tmp/gst-www && head -c 30000 /dev/zero > /tmp/gst-www/file && chmod -R a+rX /tmp/gst-www

try() {
  title=$1
  shift
  echo
  echo "## $title"
  "$gst" --url http://127.0.0.1:8080/slow --ready / --upload / "$@" 2>/dev/null
  if [ $? -eq 2 ]; then
    echo "could not run: $title"
    exit 2
  fi
}

export PORT=8080
try "Node.js, no handler" -- node node_plain.js
try "Node.js, no handler, as process 1" --pid1 --balancer 0 -- node node_plain.js
try "Node.js, server.close()" -- node node_close.js
try "Node.js, server.close(), npm start" --balancer 0 -- npm start
try "Node.js, server.close(), npm start, as process 1" --pid1 --balancer 0 -- npm start
try "uvicorn" --stream /events -- uvicorn --port 8080 app_asgi:app
try "uvicorn, 4 workers" --stream /events --balancer 0 -- uvicorn --workers 4 --port 8080 app_asgi:app
try "gunicorn, 4 sync workers" --count 4 -- gunicorn -w 4 -b 127.0.0.1:8080 app_wsgi:app
try "gunicorn, gthread" -- gunicorn -w 2 --threads 16 -b 127.0.0.1:8080 app_wsgi:app
try "flask run" --balancer 0 -- flask --app app_wsgi run --port 8080
try "nginx, SIGTERM" -- nginx -c "$PWD/nginx.conf"
try "nginx, SIGQUIT" --signal QUIT --balancer 0 -- nginx -c "$PWD/nginx.conf"

for program in node_plain.js node_close.js; do
  try "Docker, $program" --balancer 0 --cleanup "docker rm -f gst-web" -- \
    docker run --rm --name gst-web --network host -v "$PWD:/app" -w /app -e PORT=8080 node:22-alpine node $program
done
