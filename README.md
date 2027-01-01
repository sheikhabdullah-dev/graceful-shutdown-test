# graceful-shutdown-test

Find the requests that your web server loses on every restart or deploy.

![Ten requests that were running when SIGTERM came, and none got an answer](docs/lost.svg)

On each deploy your platform sends SIGTERM to the old server. Requests that are running at that moment should still be answered. Many servers drop them, and it shows up only as a few 502 errors that nobody can repeat.

`graceful-shutdown-test` repeats them. It starts your server several times, sends SIGTERM while requests are at every stage, and shows which clients got no answer, why, and what to change. It works with any HTTP/1.1 server in any language, and with Docker containers.

```
$ graceful-shutdown-test --url http://127.0.0.1:8080/slow --ready / --balancer 0 -- npm start
SIGTERM, 30s to stop. GET /slow normally takes 501ms.
...
FAIL  finishes running requests
      10 of 10 were lost: 10 without an answer
      why: the started process ended 4ms after the signal while "node node_close.js" was still running. A container ends with its first process
      fix: start the server itself, not through a shell or package script. Use --pid1 to test it as the first process of a container
...
2 problems found.
```

## Install

```
go install github.com/sheikhabdullah-dev/graceful-shutdown-test@latest
```

One program, no dependencies. Linux and macOS. On Windows, use WSL.

## Use

Put the command that starts your server after `--`, and name a route that takes a moment to answer, such as half a second:

```
graceful-shutdown-test --url http://127.0.0.1:8080/slow -- ./server
```

With more routes it can check more. `--ready` is a fast one, `--upload` takes a POST body, and `--stream` never ends, such as server-sent events:

```
graceful-shutdown-test --url http://127.0.0.1:8000/report --ready /health --upload /files --stream /events -- uvicorn app:app
```

A container works too. `--network host` avoids Docker's own proxy, which takes connections even when your server does not:

```
graceful-shutdown-test --url http://127.0.0.1:8080/slow --cleanup "docker rm -f web" -- docker run --name web --network host my-image
```

| Option | What it does |
|---|---|
| `--pid1` | Run the server as process 1, as a container does, without needing a container (Linux) |
| `--grace 30s` | Time to stop before the server is killed. Kubernetes gives 30s, `docker stop` 10s |
| `--balancer 60s` | How long your load balancer keeps idle connections. AWS ALB: 60s. 0 leaves out the check, which saves up to a minute |
| `--lag 5s` | New connections must be answered for this long after the signal |
| `--signal QUIT` | Use another signal |
| `--count 10` | Requests at the same time in each check |
| `--json`, `--svg` | Also write the result, or a picture of the failed checks, to a file |

It exits with 0 if nothing failed, 1 if something did, and 2 if it could not run, so it can be a step in CI.

## What it checks

| Check | What goes wrong |
|---|---|
| Stops when nothing is running | The signal never reaches the server, often because of a shell or `npm start`. As process 1 of a container, a program without a handler ignores SIGTERM |
| Finishes running requests | Clients that wait for an answer, or are in the middle of one, get nothing or half |
| Takes uploads to the end | The server leaves while a client is still sending |
| Open connections after the signal | A load balancer sends the next request on a connection that the server is about to drop |
| New connections after the signal | The server still lets clients connect, but nobody answers them |
| Stops while a client keeps a connection open, or reads a stream | One quiet client blocks the stop until everything is killed |
| Keeps idle connections longer than the load balancer | The server closes a connection just when the load balancer uses it, which gives a 502 now and then, even without a deploy |

Each request is first made without a signal, so an answer counts as lost only if the same request works normally.

## Well-known servers

Measured on GitHub's Ubuntu machines on 1 January 2027 with the settings each server starts with. The programs and commands are in [examples](examples), and CI runs them on each push.

| Server | Running requests | New connections after SIGTERM | Idle connections closed after |
|---|---|---|---|
| Node.js 22, no handler | **10 of 10 lost** | refused | 6s |
| Node.js 22, no handler, in Docker | **never stops**, killed after 30s | | |
| Node.js 22, `server.close()` | all answered | refused | 6s |
| the same, started with `npm start` (npm 10) | **10 of 10 lost** | refused | |
| uvicorn 0.58 | all answered | refused | 5s |
| uvicorn 0.58, 4 workers | all answered | **2 to 4 of 12 to 15 accepted, then lost** | |
| gunicorn 27, threads | all answered | **8 of 10 accepted, then lost** | 2s |
| gunicorn 27, 4 sync workers | all 4 answered, 1 of 4 uploads lost | **8 of 9 accepted, then lost** | no idle connections |
| `flask run`, Flask 3.1 | **10 of 10 lost** | refused | no idle connections |
| nginx 1.28, SIGTERM | **10 of 10 cut off** | refused | more than 60s |
| nginx 1.28, SIGQUIT | all answered | refused | |

Three more things it showed:

- **uvicorn with an open event stream** did not stop until it was killed after 30 seconds.
- **`npm start` as process 1** lost nothing, but ended with exit code 1, which looks like a crash.
- **nginx** means to stop at once on SIGTERM. SIGQUIT is its graceful signal, and the official nginx image asks for it.

## Limits

- HTTP/1.1 without TLS. Test behind your TLS proxy, not through it.
- It tests the server on one machine. It does not test your load balancer or your Kubernetes settings.
- A request and the close of its connection can cross on the way. If that is all that happened, the report says so in a `NOTE` and does not fail.
- `--pid1` needs root or user namespaces. On Ubuntu 24.04 and newer, those may be switched off for normal users.

## License

MIT
