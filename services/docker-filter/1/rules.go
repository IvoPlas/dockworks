package main

// ruleDocs is the list of every rule id the filter can log, with what the rule protects.
// Allow rules are the ids of the routes a job may use; deny rules are the reasons for a deny.
// A decision with an id that is not in this table is reported as "undocumented:<id>" and the tests fail.
// Everything that matches no route is denied with "default-deny".
var ruleDocs = map[string]string{
	// --- request hygiene: the same request must mean the same thing to the filter and to Docker ---
	"path-noncanonical":  "deny: the path is not in canonical form (dot segments, double or encoded slashes, NUL); the filter and Docker could read it differently",
	"version-range":      "deny: API version prefix outside the range the rules were written for",
	"upgrade-unexpected": "deny: the request asks for a protocol upgrade on a route that never upgrades",
	"body-invalid":       "deny: the JSON body has unknown fields, trailing data or does not decode into Docker's own structure",
	"body-too-large":     "deny: a JSON body larger than 1 MiB",
	"upstream-error":     "deny: the filter could not ask Docker about a container or network (fails closed)",
	"default-deny":       "deny: no route of the rule table matches (anything not listed is refused)",

	// --- metadata ---
	"meta-read":    "allow: _ping, version and info",
	"events-scope": "allow: events, only filtered to the job project label",
	"events-open":  "deny: events without a job project label filter (they carry labels and commands of every container)",
	"distribution": "allow: registry manifest lookup (distribution inspect)",
	"system-df":    "deny: system df lists every container, image and volume",

	// --- containers ---
	"container-list":             "allow: container list, only filtered to the job project label",
	"container-list-open":        "deny: container list without a job project label filter",
	"container-read":             "allow: inspect, logs, top, stats, changes, wait, resize and attach/ws of a job container",
	"container-lifecycle":        "allow: stop, kill, pause, unpause of a job container",
	"container-start":            "allow: start of a job container whose HostConfig passes the create rules",
	"container-restart":          "allow: restart of a job container",
	"container-rename":           "allow: rename of a job container to another job name (compose recreate)",
	"container-rename-name":      "deny: rename to a name that is not a job name or is a platform name",
	"container-remove":           "allow: remove of a job container",
	"container-attach":           "allow: attach to a job container whose HostConfig passes the create rules",
	"container-read-platform":    "allow: inspect of the platform container a job may exec in (the docker CLI inspects before it execs); enforce mode reduces the answer to id, name and state",
	"container-restart-platform": "allow: restart of the one platform container a job may restart (the tunnel watchdog)",
	"container-update":           "deny: update changes resource limits and restart policy of a running container",
	"container-archive":          "deny: archive/cp and export read and write the container file system (secrets in Traefik, Forgejo)",
	"container-prune":            "deny: prune removes stopped containers of everyone",
	"container-commit":           "deny: commit turns a container into an image",
	"target-platform":            "deny: the container is not a job container (platform or other project): no exec, attach, logs, inspect, start, stop or remove",
	"target-absent":              "deny: the container does not exist and the name is not a job name",
	"target-hostconfig":          "deny: the job container's HostConfig would not pass the create rules (created outside the filter)",

	// --- create ---
	"container-create":    "allow: create of a job container that passes every create rule",
	"create-project":      "deny: the container does not carry a job compose project label",
	"create-name":         "deny: container name is not a job name",
	"name-platform":       "deny: name, alias or hostname of a platform service (container or host name hijack)",
	"label-traefik-key":   "deny: a Traefik label key outside the allowed set",
	"label-traefik-value": "deny: a Traefik label value outside the allowed form (router rule other than Host(`zaken-*.<dev domain>`), @internal, @file)",
	"hc-privileged":       "deny: privileged container",
	"hc-capadd":           "deny: added Linux capabilities",
	"hc-devices":          "deny: devices, device cgroup rules or device requests",
	"hc-security-opt":     "deny: security options other than no-new-privileges (seccomp, apparmor and label can switch isolation off)",
	"hc-sysctls":          "deny: sysctls",
	"hc-cgroup":           "deny: cgroup parent, cgroup or cgroup namespace other than private",
	"hc-ipc":              "deny: IPC mode other than private, shareable, none or a job container",
	"hc-pid":              "deny: PID mode other than the default (host PID namespace shows every process of the VM)",
	"hc-uts":              "deny: UTS namespace other than the default",
	"hc-userns":           "deny: user namespace mode other than the default",
	"hc-runtime":          "deny: runtime other than runc, or isolation other than the default",
	"hc-network-mode":     "deny: network mode host, another container, or a network that is not a job network (includes the platform network)",
	"hc-ports":            "deny: published ports that are not bound to 127.0.0.1, or publish-all",
	"hc-volumes-from":     "deny: volumes-from a container that is not a job container",
	"hc-links":            "deny: links to a container that is not a job container",
	"hc-bind":             "deny: bind mount of a host path outside the allowed roots or files, or in a non-canonical form",
	"hc-volume":           "deny: named volume that is not a job volume, or a volume driver other than local",
	"hc-mount-type":       "deny: mount type other than bind, volume or tmpfs, or mount options that change propagation or driver",
	"hc-log":              "deny: log driver other than json-file or local",
	"hc-masked-paths":     "deny: masked or read-only paths set to an empty list (unmasks /proc and /sys)",
	"hc-misc":             "deny: annotations, container id file or storage options",
	"net-endpoint":        "deny: an endpoint on a network that is not a job network, with a fixed IP, MAC, driver options or links",

	// --- exec ---
	"exec-job":          "allow: exec create in a job container (never privileged)",
	"exec-platform":     "allow: the one exact command a job may run in a platform container (rabbitmqctl delete_vhost for a job vhost)",
	"exec-privileged":   "deny: exec with Privileged (escape from the container)",
	"exec-platform-cmd": "deny: exec in a platform container other than the exact allowed command",
	"exec-start":        "allow: start of an exec instance this socket created and judged",
	"exec-unknown":      "deny: exec instance not created through this filter socket (also after a filter restart: fails closed)",
	"exec-denied":       "deny: start of an exec instance whose create was denied",
	"exec-resize":       "allow: resize or inspect of an exec instance this socket created",

	// --- networks ---
	"network-list":          "allow: network list, only filtered to job project labels or job network names",
	"network-list-open":     "deny: network list without such a filter (it lists the platform networks)",
	"network-read":          "allow: inspect of a job network",
	"network-platform":      "deny: the network is not a job network (inspect shows every container on it)",
	"network-create":        "allow: create of a job network with the default driver and no options",
	"network-create-rules":  "deny: create of a network with another name, driver, options, IPAM driver or config-from",
	"network-remove":        "allow: remove of a job network",
	"network-connect":       "allow: connect of a job container or one of the four shared platform services to a job network",
	"network-connect-rules": "deny: connect of another container, with a fixed IP, MAC, driver options, links or a platform alias for a job container",
	"network-disconnect":    "allow: disconnect from a job network",
	"network-prune":         "deny: prune removes networks of everyone",

	// --- volumes ---
	"volume-list":         "allow: volume list, only filtered to job project labels or job volume names",
	"volume-list-open":    "deny: volume list without such a filter",
	"volume-read":         "allow: inspect of a job or anonymous volume",
	"volume-create":       "allow: create of a job or anonymous volume with the local driver and no driver options",
	"volume-create-rules": "deny: create of a volume with another name, a driver other than local, driver options (they can bind any host path) or a cluster spec",
	"volume-remove":       "allow: remove of a job or anonymous volume",
	"volume-other":        "deny: volume that is not a job volume (inspect and remove)",
	"volume-prune":        "deny: prune removes volumes of everyone",

	// --- images and build ---
	"image-read":     "allow: image list, inspect and history",
	"image-pull":     "allow: pull (fromImage only)",
	"image-pull-src": "deny: import from a URL or stdin (fromSrc) or with changes",
	"image-tag":      "allow: tag (agent-team#63 narrows the tag namespace)",
	"image-remove":   "allow: remove of an image",
	"image-write":    "deny: load, save, push, search, commit, prune: images leave or enter the host",
	"build":          "allow: build with the default network, a context sent by the client and no remote URL",
	"build-rules":    "deny: build from a remote URL, with host networking or another cgroup parent",
	"build-session":  "allow: BuildKit session and gRPC streams of an allowed build (opaque after the upgrade)",
	"build-control":  "deny: build prune and cancel",

	// --- everything else that Docker has ---
	"deny-swarm": "deny: swarm, services, nodes, tasks, secrets, configs, plugins, auth",
}
