# Runbook: the Docker filter for the host-job runners

Owner: devops-agent (platform). Story: IvoPlas/agent-team#61 (filter, report mode), #64 (enforce), #63 (bind swap and image hardening).

The two host-job runners (`forgejo-runner-zaken_12` and `forgejo-runner-regie_12`) run their jobs as root inside the runner container and
used to mount `/var/run/docker.sock`. Full Docker access is full control of the Docker VM: a job could exec into Traefik, inspect any
container or start a container that mounts the host. They now talk to a **filter** over a unix socket instead. The filter decides per
request, from a rule table, whether a job may do that.

| | |
|---|---|
| Services | `docker-filter-zaken_1` and `docker-filter-regie_1` (containers `dockworks_docker-filter-zaken_1` / `-regie_1`), one per runner |
| Code | `services/docker-filter/1/` (Go, about 1,200 lines with the tests; a static binary in a `scratch` image) |
| Sockets | named volumes `dockworks_docker-filter-zaken` / `-regie`: the filter writes, its runner mounts it read-only at `/run/docker-filter`; `DOCKER_HOST=unix:///run/docker-filter/docker.sock` |
| Mode | `FILTER_MODE` in `docker-compose.yaml`: **`report`** (log only, refuse nothing) or `enforce` (refuse with 403). Enforce is a reviewed change of that one line (agent-team#64) |
| Hardening | read-only root file system, no capabilities, `no-new-privileges`, no network (`network_mode: none`), built from a digest-pinned builder, dependencies pinned by `go.sum` |
| Not covered here | the other three runners (`forgejo-runner_12`, `-gesprek_12`, `-nacht_12`), Traefik and Sablier still use the raw socket (read-only provider use / out of scope, agent-team#63) |

## 1. What the filter does

1. **Canonical path.** The path must be clean (no `..`, `//`, encoded slashes, NUL) and the API version prefix, if any, within 1.40 to 1.57.
2. **Route table** (`engine.go`, `buildRoutes`): method + path pattern. Anything that matches no route is denied (`default-deny`).
   A route decides with a rule id (`rules.go`: one line of description per id).
3. **Names are resolved by the filter, not by the job.** A container reference in the path is looked up with the daemon. A *job container*
   is a container whose `com.docker.compose.project` label matches `FILTER_PROJECT_RE` (default `^zaken(-[a-z0-9]+)?$`). Exec, attach, logs,
   inspect, start, stop, remove and so on are only allowed on job containers. In enforce mode the request is forwarded with the full id.
4. **Bodies are decoded into Docker's own structures** (`github.com/moby/moby/api`), unknown fields and trailing data are refused, and
   in enforce mode the filter forwards the *re-encoded* structure: Docker and the filter can never read a request differently (duplicate
   keys, different key casing).
5. **Create rules** (`create.go`): no privileged, no added capabilities, no devices, no seccomp/apparmor changes (only
   `no-new-privileges`), no host namespaces, no sysctls, host ports only on 127.0.0.1, binds only below `FILTER_BIND_ROOTS` or exactly
   `FILTER_BIND_FILES` (clean absolute paths, compared by whole path segments), named volumes only with the job prefix, no foreign
   networks (the platform network is not allowed), no platform names as container name, alias or hostname, Traefik labels only
   as a job router with `Host(` + job name + `.` + dev domain + `)`, no empty `MaskedPaths`/`ReadonlyPaths`.
6. **Exec**: never `Privileged`; in a job container only when that container's HostConfig passes the create rules; in a platform
   container only the exact `rabbitmqctl delete_vhost <job vhost>`. Exec ids are remembered per filter process (in memory): after a
   filter restart every old id is refused (`exec-unknown`, fails closed).
7. **Listings** (`/containers/json`, `/events`, `/networks`, `/volumes`) are only allowed with a filter on the job project label (or job names).
8. **Streams** (attach, exec start, BuildKit `/session` and `/grpc`) are forwarded as raw streams with a separate half-close per direction
   (`docker exec -i ... < dump` needs it).

## 2. Read the decisions

One log line per decision, key=value, no request bodies, no query strings, no environment:

    level=info msg=decision client=zaken mode=report decision=would_deny rule=hc-ports method=POST route=/containers/create target="zaken-acc-web-1" path="/containers/create"

`decision` is `would_allow` / `would_deny` in report mode and `allow` / `deny` in enforce mode. `path` is only present on a deny.
`detail` (only for `body-invalid`) names the field that did not decode, never a value.

    bin/filter-summary                       # counts per client, rule, route and runner task, for the last 7 days
    bin/filter-summary --since 24h --clients zaken
    docker logs --since 1h dockworks_docker-filter-zaken_1 2>&1 | grep would_deny

`bin/filter-summary` attributes a decision to the runner task that was running at that moment (the runners have capacity 1). Logs are
kept by Docker (50 MB times 20 files per filter); do not copy them anywhere, read counts.

## 3. Add a rule (a job needs a Docker action that is denied)

Test first, then the rule:

1. Reproduce the request shape. In report mode the log shows `would_deny`, the `rule` and the `path`; a body that did not decode shows `detail`.
2. Add a case to `matrix()` in `services/docker-filter/1/engine_test.go` (`okc` for an allowed shape, `noc` for one that must stay refused).
   The test fails because the rule does not exist yet. `TestMatrix` also fails when a rule id has no case, and a rule id without a
   description in `rules.go` is refused at runtime as `undocumented:<id>`.
3. Add or change the route or rule (`engine.go`, `routes.go`, `create.go`) and its description in `rules.go` (one id, one line, `allow:` or `deny:`).
4. `tests/docker-filter/run.sh` (runs `go vet` and `go test` in a container, then checks the compose wiring). The image build runs the same
   tests, so an image with a failing rule table cannot be built.
5. Rebuild and restart **only the filters**: `docker compose build docker-filter-zaken_1 && docker compose up -d --no-deps docker-filter-zaken_1 docker-filter-regie_1`.
   A job that runs while the filter restarts fails its Docker calls: do it when no job runs (`docker exec dockworks_forgejo-runner-zaken_12 ps`
   shows only `forgejo-runner daemon`).

Tighten a rule the same way. Never loosen a rule by matching a wider pattern "to make the log quiet": find the exact request.

## 4. Apply and roll back

Apply (the live checkout is only changed when the branch is merged; until then use the compose file of the branch):

    # build the two images from the branch (the compose build context is the project directory)
    docker build -t dockworks-docker-filter:1 <branch>/services/docker-filter/1
    docker build -t main-forgejo-runner-zaken_12 <branch>/services/forgejo-runner-zaken/12   # config.yml now sets DOCKER_HOST
    docker tag main-forgejo-runner-zaken_12 main-forgejo-runner-regie_12
    # filters first, then the two runners, each when idle
    docker compose -p main --project-directory <live checkout> -f <branch>/docker-compose.yaml up -d --no-deps --no-build docker-filter-zaken_1 docker-filter-regie_1
    docker compose -p main --project-directory <live checkout> -f <branch>/docker-compose.yaml up -d --no-deps --no-build forgejo-runner-zaken_12
    docker compose -p main --project-directory <live checkout> -f <branch>/docker-compose.yaml up -d --no-deps --no-build forgejo-runner-regie_12

Roll back (raw socket again, filters stay but unused): `git revert` the merge, or use the previous compose file the same way, and re-tag the
previous runner image (its id is in the devops report). After the rollback the runners have the raw socket again: the risk that this
story closes is open again.

If the filter is down: jobs cannot reach Docker (the `docker` CLI says it cannot connect). `docker restart dockworks_docker-filter-zaken_1`
(the socket is recreated in the same volume, the runner keeps its mount). A failing health check (`/docker-filter healthcheck`) means the
filter or Docker does not answer; it does not look at jobs.

After recreating Traefik, RabbitMQ or Mailpit (or Redis): run the story-network reconnect of the Zaken side (`tools/story.sh netwerken`), the
recreated container is not on the story networks any more. The filter itself is not on any network.

## 5. Known limits (on purpose, tracked)

- **Report mode refuses nothing.** The token risk stays open until enforce (agent-team#64); the owner reviews a full week of reports first.
- **Bind sources are resolved at every container start**, also by Sablier and by `restart: on-failure` (their sockets do not pass the filter):
  a job that swaps a directory below an allowed root for a symbolic link can make the next start mount something else. Closing this is agent-team#63.
- **BuildKit** (`/session`, `/grpc`) is forwarded opaque: what a build does inside the daemon is not judged. Image tags and digest pins: agent-team#63.
- **Mailpit** stays readable from CI, as before. **Traefik and Sablier** keep the raw socket (read-only provider use / out of scope).
- The rules read the **current** API (1.40 to 1.57). A new Docker release with a request field the rules do not know is refused as `body-invalid`
  (a deliberate fail-closed): bump `github.com/moby/moby/api` in `go.mod`, run the tests and rebuild.
