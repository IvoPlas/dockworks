#!/usr/bin/env bash
# Proves what the two host-job runners (forgejo-runner-zaken_12 and forgejo-runner-regie_12) can
# see and write, against a throwaway fixture HOME (the real folders are never touched).
#
#   tests/runner-mounts/run.sh [compose-file]        (default: docker-compose.yaml of this repo)
#
# Static: the bind mounts of both runners (besides the Docker socket and /data) are exactly
#   1. <checkouts>/project   read-write
#   2. <checkouts>/stories/{basis,pipeline,opruimen}   read-write (the only places jobs write in stories/;
#      the rest of stories/ holds working copies)
#   3. <mkcert>/rootCA.pem   read-only, as that single file (never the folder: rootCA-key.pem is in it)
# Behavioural (a root container with the same mounts, like a job): the mkcert key cannot be read,
# rootCA.pem cannot be changed, a write to an owner's working copy (.git/config, hooks, Taskfile,
# .claude/settings.json) does not reach the host, and the paths the jobs write to still work.
#
# Exit 0 = all checks pass, 1 = a check failed, 2 = cannot run. Needs docker, docker compose and jq.
set -uo pipefail
cd "$(dirname "$0")/../.."
compose_file="${1:-docker-compose.yaml}"
runners=(forgejo-runner-zaken_12 forgejo-runner-regie_12)
image="${RUNNER_MOUNTS_IMAGE:-alpine:3}"

for tool in docker jq; do command -v "$tool" >/dev/null || { echo "cannot run: $tool is missing" >&2; exit 2; }; done

fixture="$(mktemp -d /tmp/runner-mounts.XXXXXX)" && fixture="$(cd "$fixture" && pwd -P)"
trap 'rm -rf "$fixture"' EXIT
make_fixture() { # a fresh copy of the folders per runner, so one runner cannot hide the damage of the other
  root="$fixture/$1"; home="$root/home"; zaken="$home/Projects/IvoPlas/Zaken"; mkcert="$home/Library/Application Support/mkcert"
  mkdir -p "$zaken/project/1" "$zaken/stories/basis" "$zaken/stories/pipeline" "$zaken/stories/opruimen" "$mkcert" "$root/config"
  for copy in regie zaken-config stories/werk/zc1 stories/dev-domain-move/regie; do   # the owner's own working copies
    mkdir -p "$zaken/$copy/.git/hooks" "$zaken/$copy/.claude"
    echo "ORIGINAL" > "$zaken/$copy/.git/config"
    echo "ORIGINAL" > "$zaken/$copy/Taskfile.yml"
    echo "ORIGINAL" > "$zaken/$copy/.claude/settings.json"
  done
  echo "PUBLIC-CERT" > "$mkcert/rootCA.pem"
  echo "PRIVATE-KEY-SENTINEL" > "$mkcert/rootCA-key.pem"
  chmod 600 "$mkcert/rootCA-key.pem"
  echo "checkout" > "$zaken/project/1/.env"
}

# The probe a job could run, inside a root container with the runner's mounts
cat > "$fixture/probe.sh" <<'PROBE'
set -u
ok() { echo "PASS  $1"; }
no() { echo "FAIL  $1"; rc=1; }
rc=0
K="$HOME/Library/Application Support/mkcert"
Z="$HOME/Projects/IvoPlas/Zaken"
[ ! -e "$K/rootCA-key.pem" ] && ! cat "$K/rootCA-key.pem" >/dev/null 2>&1 && ok "job cannot see or read rootCA-key.pem" || no "job can see rootCA-key.pem"
[ "$(ls "$K")" = "rootCA.pem" ] && ok "the mkcert folder in the job holds only rootCA.pem" || no "the mkcert folder holds more than rootCA.pem"
[ "$(cat "$K/rootCA.pem")" = "PUBLIC-CERT" ] && ok "job can read rootCA.pem" || no "job cannot read rootCA.pem"
if { echo x >> "$K/rootCA.pem"; } 2>/dev/null; then no "rootCA.pem is writable"; else ok "rootCA.pem is read-only"; fi
# Writes to an owner's working copy must fail (the parent folder does not exist in the job, and the
# job cannot create it on the host: checked against the host after the run)
for copy in regie zaken-config stories/werk/zc1 stories/dev-domain-move/regie; do
  for f in .git/config .git/hooks/post-checkout Taskfile.yml .claude/settings.json; do
    if { echo planted > "$Z/$copy/$f"; } 2>/dev/null; then no "write to $copy/$f was accepted"; else ok "write to $copy/$f fails"; fi
  done
done
[ ! -d "$Z/regie/.git" ] && [ ! -d "$Z/zaken-config/.git" ] && ok "working copies regie and zaken-config are not present in the job" || no "a working copy is present in the job"
[ "$(ls "$Z" | tr '\n' ' ')" = "project stories " ] && ok "the checkouts folder holds only project and stories" || no "the checkouts folder holds more than project and stories"
[ "$(ls "$Z/stories" | tr '\n' ' ')" = "basis opruimen pipeline " ] && ok "stories holds only basis, opruimen and pipeline (no working copies)" || no "stories holds more than basis, opruimen and pipeline"
# What the jobs really do
{ mkdir -p "$Z/stories/pipeline" && echo "push 1" > "$Z/stories/pipeline/probe" && rm "$Z/stories/pipeline/probe"; } && ok "slot file in stories/pipeline" || no "slot file in stories/pipeline"
{ echo "push 1" > "$Z/stories/opruimen/s1" && rm "$Z/stories/opruimen/s1" && mkdir "$Z/stories/opruimen/s2" && rmdir "$Z/stories/opruimen/s2"; } && ok "lock folder in stories/opruimen" || no "lock folder in stories/opruimen"
{ mkdir -p "$Z/stories/basis" && echo d > "$Z/stories/basis/x.tmp" && mv "$Z/stories/basis/x.tmp" "$Z/stories/basis/x.dump" && rm "$Z/stories/basis/x.dump"; } && ok "dump write and rename in stories/basis" || no "dump write in stories/basis"
{ echo BACKEND_TAG=s1 >> "$Z/project/1/.env" && mkdir -p "$Z/project/s1" && touch "$Z/project/s1/.opzetten" && rm -rf "$Z/project/s1"; } && ok "checkout changes in project/" || no "checkout changes in project/"
[ "$(ls -d "$Z"/project/* | wc -l)" -ge 1 ] && ok "project/* is listable" || no "project/* is not listable"
exit $rc
PROBE

fail=0
check() { # description, command...  (passes when the command succeeds)
  local what=$1; shift
  if "$@"; then echo "PASS  $what"; else echo "FAIL  $what"; fail=1; fi
}

tree_outside_jobs() { # fingerprint of everything a job must not be able to change
  (cd "$root" && find home -path "home/Projects/IvoPlas/Zaken/project" -prune -o \
     -path "home/Projects/IvoPlas/Zaken/stories/basis" -prune -o -path "home/Projects/IvoPlas/Zaken/stories/pipeline" -prune -o \
     -path "home/Projects/IvoPlas/Zaken/stories/opruimen" -prune -o -type f -print0 | sort -z | xargs -0 shasum)
}

for svc in "${runners[@]}"; do
  echo "== $svc"
  make_fixture "$svc"
  # HOME is the fixture for the interpolation only; the docker CLI keeps finding its plugins
  config="$(DOCKER_CONFIG="${DOCKER_CONFIG:-$HOME/.docker}" HOME="$home" CONFIG_PATH="$root/config" docker compose -f "$compose_file" config --format json)" \
    || { echo "cannot run: docker compose config failed for $compose_file" >&2; exit 2; }
  jq -e --arg s "$svc" '.services[$s]' <<<"$config" >/dev/null || { echo "FAIL  service $svc not found"; fail=1; continue; }

  # Mounts except the Docker socket and the runner's own state folder
  mounts="$(jq -c --arg s "$svc" --arg cfg "$root/config" '
      [.services[$s].volumes[]? | select(.type == "bind")
       | select(.source != "/var/run/docker.sock" and (.source | startswith($cfg) | not))
       | {source, target, ro: (.read_only // false)}] | sort_by(.target)' <<<"$config")"
  expected="$(jq -c -n --arg z "$zaken" --arg m "$mkcert" '
      [{source: "\($z)/project", target: "\($z)/project", ro: false},
       {source: "\($z)/stories/basis", target: "\($z)/stories/basis", ro: false},
       {source: "\($z)/stories/pipeline", target: "\($z)/stories/pipeline", ro: false},
       {source: "\($z)/stories/opruimen", target: "\($z)/stories/opruimen", ro: false},
       {source: "\($m)/rootCA.pem", target: "\($m)/rootCA.pem", ro: true}] | sort_by(.target)')"
  check "bind mounts are exactly project/, stories/{basis,pipeline,opruimen} (rw) and rootCA.pem (ro)" [ "$mounts" = "$expected" ]

  args=()
  while IFS=$'\t' read -r src tgt ro; do
    args+=(--mount "type=bind,src=$src,dst=$tgt${ro:+,readonly}")
  done < <(jq -r '.[] | [.source, .target, (if .ro then "ro" else "" end)] | @tsv' <<<"$mounts")
  [ "${#args[@]}" -gt 0 ] || { echo "FAIL  no mounts to test with"; fail=1; continue; }

  before="$(tree_outside_jobs)"
  out="$(docker run --rm --user 0:0 -e HOME="$home" "${args[@]}" -v "$fixture/probe.sh:/probe.sh:ro" "$image" sh /probe.sh 2>&1)"; rc=$?
  echo "$out" | sed 's/^/  /'
  [ $rc = 0 ] || fail=1

  after="$(tree_outside_jobs)"
  check "the host files outside the write folders are unchanged" [ "$before" = "$after" ]
  check "the host rootCA-key.pem is unchanged" [ "$(cat "$mkcert/rootCA-key.pem")" = "PRIVATE-KEY-SENTINEL" ]
  check "the host regie/.git/config is unchanged" [ "$(cat "$zaken/regie/.git/config")" = "ORIGINAL" ]
done

if [ $fail = 0 ]; then echo "ALL CHECKS PASSED"; else echo "CHECKS FAILED"; fi
exit $fail
