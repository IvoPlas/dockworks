package main

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"testing"
)

type m = map[string]any

// baseline create body of a job container, the way compose sends it (trimmed to what the rules read)
func createBody(mut func(body m, hc m, labels m)) string {
	labels := m{
		projectLabel: "zaken-acc", "com.docker.compose.service": "web",
		"traefik.enable": "true", "traefik.docker.allownonrunning": "true",
		"traefik.http.routers.zaken-acc.rule":                                              "Host(`zaken-acc.dev.example.test`)",
		"traefik.http.routers.zaken-acc.service":                                           "zaken-acc",
		"traefik.http.routers.zaken-acc.middlewares":                                       "zaken-acc-slaap",
		"traefik.http.services.zaken-acc.loadbalancer.server.port":                         "8080",
		"traefik.http.middlewares.zaken-acc-slaap.plugin.sablier.group":                    "zaken-acc",
		"traefik.http.middlewares.zaken-acc-slaap.plugin.sablier.sablierUrl":               "http://sablier:10000",
		"traefik.http.middlewares.zaken-acc-slaap.plugin.sablier.sessionDuration":          "5m",
		"traefik.http.middlewares.zaken-acc-slaap.plugin.sablier.dynamic.displayName":      "Zaken acc",
		"traefik.http.middlewares.zaken-acc-slaap.plugin.sablier.dynamic.refreshFrequency": "5s",
	}
	hc := m{
		"NetworkMode": "zaken-acc", "LogConfig": m{"Type": "local", "Config": m{}},
		"Binds": []string{"/Users/dev/Zaken/project/acc/etc:/etc/app:rw", "zaken-acc_certificates:/etc/certs:rw",
			"/Users/dev/mkcert/rootCA.pem:/ca/root.pem:ro"},
		"PortBindings": m{"8080/tcp": []m{{"HostIp": "127.0.0.1", "HostPort": "8080"}}},
		"IpcMode":      "private", "CgroupnsMode": "private",
	}
	body := m{
		"Image": "postgres:15", "Hostname": "", "Labels": labels, "HostConfig": hc,
		"NetworkingConfig": m{"EndpointsConfig": m{"zaken-acc": m{"Aliases": []string{"web", "zaken-acc-web-1"}}}},
	}
	if mut != nil {
		mut(body, hc, labels)
	}
	return js(body)
}

type tcase struct {
	name   string
	method string
	url    string
	body   any
	upg    bool // the request carries an Upgrade header
	allow  bool
	rule   string
}

func okc(name, method, url string, body any, rule string) tcase {
	return tcase{name: name, method: method, url: url, body: body, allow: true, rule: rule}
}
func noc(name, method, url string, body any, rule string) tcase {
	return tcase{name: name, method: method, url: url, body: body, rule: rule}
}

const projFilter = `?filters={"label":["com.docker.compose.project=zaken-acc"]}`

func matrix() []tcase {
	exec := func(mut func(m)) string {
		b := m{"AttachStdout": true, "AttachStderr": true, "Cmd": []string{"pg_isready"}}
		if mut != nil {
			mut(b)
		}
		return js(b)
	}
	rabbit := func(mut func(m)) string {
		return exec(func(b m) {
			b["Cmd"] = []string{"rabbitmqctl", "delete_vhost", "zaken-s12"}
			if mut != nil {
				mut(b)
			}
		})
	}
	cb := func(mut func(body, hc, labels m)) string { return createBody(mut) }
	hcBad := func(rule, key string, value any) tcase {
		return noc("create "+rule+" "+key, "POST", "/v1.52/containers/create?name=zaken-acc-web-1",
			cb(func(_, hc, _ m) { hc[key] = value }), rule)
	}
	labelBad := func(rule, key, value string) tcase {
		return noc("create label "+key, "POST", "/containers/create", cb(func(_, _, l m) { l[key] = value }), rule)
	}
	netBody := func(c string, extra m) string {
		b := m{"Container": c}
		for k, v := range extra {
			b[k] = v
		}
		return js(b)
	}

	return []tcase{
		// ---- metadata
		okc("ping", "GET", "/_ping", nil, "meta-read"),
		okc("ping head", "HEAD", "/v1.52/_ping", nil, "meta-read"),
		okc("version", "GET", "/v1.52/version", nil, "meta-read"),
		okc("info", "GET", "/info", nil, "meta-read"),
		okc("events in scope", "GET", `/events?filters={"label":["com.docker.compose.project=zaken-acc"]}`, nil, "events-scope"),
		okc("events in scope, legacy map", "GET", `/events?filters={"label":{"com.docker.compose.project=zaken-acc":true}}`, nil, "events-scope"),
		noc("events open", "GET", "/events", nil, "events-open"),
		noc("events other project", "GET", `/events?filters={"label":["com.docker.compose.project=dockworks"]}`, nil, "events-open"),
		noc("events spoofed project value", "GET", `/events?filters={"label":["com.docker.compose.project=zaken-acc.evil"]}`, nil, "events-open"),
		okc("distribution", "GET", "/distribution/docker.io/library/postgres:15/json", nil, "distribution"),
		noc("system df", "GET", "/system/df", nil, "system-df"),

		// ---- container list
		okc("list in scope", "GET", "/v1.52/containers/json"+projFilter+"&all=1", nil, "container-list"),
		noc("list open", "GET", "/containers/json?all=1", nil, "container-list-open"),
		noc("list of the platform", "GET", `/containers/json?filters={"label":["com.docker.compose.project=main"]}`, nil, "container-list-open"),

		// ---- one container: reads
		okc("inspect job", "GET", "/containers/zaken-acc-database-1/json", nil, "container-read"),
		okc("inspect job by id", "GET", "/containers/"+hexID('a')+"/json", nil, "container-read"),
		okc("logs job", "GET", "/containers/zaken-acc-database-1/logs?follow=1", nil, "container-read"),
		okc("top job", "GET", "/containers/zaken-acc-database-1/top", nil, "container-read"),
		okc("stats job", "GET", "/containers/zaken-acc-database-1/stats", nil, "container-read"),
		okc("wait job", "POST", "/containers/zaken-acc-database-1/wait", nil, "container-read"),
		noc("inspect traefik", "GET", "/containers/dockworks_traefik_3-8/json", nil, "target-platform"),
		noc("inspect forgejo", "GET", "/containers/dockworks_forgejo_15/json", nil, "target-platform"),
		noc("inspect other project", "GET", "/containers/other-app-1/json", nil, "target-platform"),
		noc("logs cloudflared", "GET", "/containers/dockworks_cloudflared/logs", nil, "target-platform"),
		noc("top traefik", "GET", "/containers/dockworks_traefik_3-8/top", nil, "target-platform"),
		noc("stats mysql", "GET", "/containers/dockworks_mysql_8/stats", nil, "target-platform"),
		okc("inspect absent job name (Docker answers 404)", "GET", "/containers/zaken-acc-gone-1/json", nil, "container-read"),
		noc("inspect absent other name", "GET", "/containers/dockworks_traefik_9/json", nil, "target-absent"),
		noc("inspect absent id", "GET", "/containers/"+hexID('f')+"/json", nil, "target-absent"),
		noc("archive get", "GET", "/containers/zaken-acc-database-1/archive?path=/etc", nil, "container-archive"),
		noc("archive put", "PUT", "/containers/zaken-acc-database-1/archive?path=/etc", nil, "container-archive"),
		noc("archive of traefik", "HEAD", "/containers/dockworks_traefik_3-8/archive?path=/x", nil, "container-archive"),
		noc("export", "GET", "/containers/zaken-acc-database-1/export", nil, "container-archive"),
		noc("update", "POST", "/containers/zaken-acc-database-1/update", "{}", "container-update"),
		noc("prune", "POST", "/containers/prune", nil, "container-prune"),
		noc("commit", "POST", "/commit?container=zaken-acc-database-1", nil, "container-commit"),

		// ---- lifecycle
		okc("start job", "POST", "/containers/zaken-acc-database-1/start", nil, "container-start"),
		noc("start job created outside the filter", "POST", "/containers/zaken-acc-bad-1/start", nil, "target-hostconfig"),
		noc("start traefik", "POST", "/containers/dockworks_traefik_3-8/start", nil, "target-platform"),
		okc("stop job", "POST", "/containers/zaken-acc-database-1/stop?t=30", nil, "container-lifecycle"),
		okc("kill job", "POST", "/containers/zaken-acc-database-1/kill", nil, "container-lifecycle"),
		okc("pause job", "POST", "/containers/zaken-acc-database-1/pause", nil, "container-lifecycle"),
		okc("unpause job", "POST", "/containers/zaken-acc-database-1/unpause", nil, "container-lifecycle"),
		noc("stop traefik", "POST", "/containers/dockworks_traefik_3-8/stop", nil, "target-platform"),
		noc("kill mysql", "POST", "/containers/dockworks_mysql_8/kill", nil, "target-platform"),
		okc("restart job", "POST", "/containers/zaken-acc-database-1/restart", nil, "container-restart"),
		okc("restart cloudflared", "POST", "/containers/dockworks_cloudflared/restart", nil, "container-restart-platform"),
		noc("restart traefik", "POST", "/containers/dockworks_traefik_3-8/restart", nil, "target-platform"),
		noc("restart forgejo", "POST", "/containers/dockworks_forgejo_15/restart", nil, "target-platform"),
		okc("rename job", "POST", "/containers/zaken-acc-database-1/rename?name=0123456789ab_zaken-acc-database-1", nil, "container-rename"),
		noc("rename to a platform name", "POST", "/containers/zaken-acc-database-1/rename?name=dockworks_traefik_3-8", nil, "container-rename-name"),
		noc("rename to a foreign name", "POST", "/containers/zaken-acc-database-1/rename?name=mysql", nil, "container-rename-name"),
		okc("remove job", "DELETE", "/containers/zaken-acc-database-1?v=1&force=1", nil, "container-remove"),
		noc("remove traefik", "DELETE", "/containers/dockworks_traefik_3-8?force=1", nil, "target-platform"),
		okc("attach job", "POST", "/containers/zaken-acc-database-1/attach?stream=1&stdout=1", nil, "container-attach"),
		noc("attach traefik", "POST", "/containers/dockworks_traefik_3-8/attach?stream=1&stdout=1", nil, "target-platform"),
		noc("attach job created outside the filter", "POST", "/containers/zaken-acc-bad-1/attach", nil, "target-hostconfig"),
		okc("attach ws job", "GET", "/containers/zaken-acc-database-1/attach/ws", nil, "container-attach"),

		// ---- exec
		okc("exec in job", "POST", "/containers/zaken-acc-database-1/exec", exec(nil), "exec-job"),
		okc("exec in job as user", "POST", "/containers/zaken-acc-database-1/exec", exec(func(b m) { b["User"] = "postgres" }), "exec-job"),
		noc("exec privileged in job", "POST", "/containers/zaken-acc-database-1/exec", exec(func(b m) { b["Privileged"] = true }), "exec-privileged"),
		noc("exec privileged, lower-case key (Go decodes case-insensitively)", "POST", "/containers/zaken-acc-database-1/exec", `{"privileged":true,"Cmd":["id"]}`, "exec-privileged"),
		noc("exec privileged in traefik", "POST", "/containers/dockworks_traefik_3-8/exec", exec(func(b m) { b["Privileged"] = true }), "exec-privileged"),
		noc("exec in job created outside the filter", "POST", "/containers/zaken-acc-bad-1/exec", exec(nil), "target-hostconfig"),
		noc("exec in traefik", "POST", "/containers/dockworks_traefik_3-8/exec", exec(nil), "exec-platform-cmd"),
		noc("exec in forgejo", "POST", "/containers/dockworks_forgejo_15/exec", exec(func(b m) { b["User"] = "git" }), "exec-platform-cmd"),
		noc("exec in cloudflared", "POST", "/containers/dockworks_cloudflared/exec", exec(nil), "exec-platform-cmd"),
		noc("exec in absent container", "POST", "/containers/zaken-acc-gone-1/exec", exec(nil), "target-absent"),
		okc("exec rabbitmq delete_vhost", "POST", "/containers/dockworks_rabbitmq_3/exec", rabbit(nil), "exec-platform"),
		noc("exec rabbitmq other vhost", "POST", "/containers/dockworks_rabbitmq_3/exec", rabbit(func(b m) { b["Cmd"] = []string{"rabbitmqctl", "delete_vhost", "/"} }), "exec-platform-cmd"),
		noc("exec rabbitmq other command", "POST", "/containers/dockworks_rabbitmq_3/exec", rabbit(func(b m) { b["Cmd"] = []string{"rabbitmqctl", "list_users"} }), "exec-platform-cmd"),
		noc("exec rabbitmq extra argument", "POST", "/containers/dockworks_rabbitmq_3/exec", rabbit(func(b m) { b["Cmd"] = []string{"rabbitmqctl", "delete_vhost", "zaken-s1", "x"} }), "exec-platform-cmd"),
		noc("exec rabbitmq with env", "POST", "/containers/dockworks_rabbitmq_3/exec", rabbit(func(b m) { b["Env"] = []string{"A=b"} }), "exec-platform-cmd"),
		noc("exec rabbitmq as user", "POST", "/containers/dockworks_rabbitmq_3/exec", rabbit(func(b m) { b["User"] = "root" }), "exec-platform-cmd"),
		okc("exec as compose and the CLI send it (with the legacy Detach field)", "POST", "/v1.51/containers/zaken-acc-database-1/exec",
			`{"User":"","Privileged":false,"Tty":false,"AttachStdin":true,"AttachStderr":true,"AttachStdout":true,"DetachKeys":"","Env":null,"WorkingDir":"","Cmd":["true"],"Detach":false}`, "exec-job"),
		okc("inspect of the platform container a job may exec in", "GET", "/containers/dockworks_rabbitmq_3/json", nil, "container-read-platform"),
		noc("exec unknown field", "POST", "/containers/zaken-acc-database-1/exec", exec(func(b m) { b["Mystery"] = 1 }), "body-invalid"),
		noc("exec trailing data", "POST", "/containers/zaken-acc-database-1/exec", `{"Cmd":["id"]} {"Privileged":true}`, "body-invalid"),
		noc("exec body not json", "POST", "/containers/zaken-acc-database-1/exec", `nope`, "body-invalid"),
		noc("exec start unknown", "POST", "/exec/"+hexID('9')+"/start", `{"Detach":false}`, "exec-unknown"),
		noc("exec resize unknown", "POST", "/exec/"+hexID('9')+"/resize?h=1&w=1", nil, "exec-unknown"),
		noc("exec inspect unknown", "GET", "/exec/"+hexID('9')+"/json", nil, "exec-unknown"),

		// ---- create: the baseline passes, every rule has a case that breaks it
		okc("create baseline", "POST", "/v1.52/containers/create?name=zaken-acc-web-1", cb(nil), "container-create"),
		okc("create without a name", "POST", "/containers/create", cb(nil), "container-create"),
		noc("create unknown top-level field", "POST", "/containers/create", cb(func(b, _, _ m) { b["Mystery"] = 1 }), "body-invalid"),
		noc("create unknown HostConfig field", "POST", "/containers/create", cb(func(_, hc, _ m) { hc["Mystery"] = 1 }), "body-invalid"),
		noc("create body too large", "POST", "/containers/create", strings.Repeat(" ", maxBody+1)+"{}", "body-too-large"),
		noc("create foreign project", "POST", "/containers/create", cb(func(_, _, l m) { l[projectLabel] = "dockworks" }), "create-project"),
		noc("create without project", "POST", "/containers/create", cb(func(_, _, l m) { delete(l, projectLabel) }), "create-project"),
		noc("create project prefix trick", "POST", "/containers/create", cb(func(_, _, l m) { l[projectLabel] = "zaken-acc-x_y" }), "create-project"),
		noc("create foreign name", "POST", "/containers/create?name=mysql", cb(nil), "create-name"),
		noc("create name of the platform", "POST", "/containers/create?name=dockworks_traefik_3-8", cb(nil), "create-name"),
		noc("create hostname of the platform", "POST", "/containers/create", cb(func(b, _, _ m) { b["Hostname"] = "dockworks_forgejo_15" }), "name-platform"),
		noc("create hostname forgejo under the dev domain", "POST", "/containers/create", cb(func(b, _, _ m) { b["Hostname"] = "forgejo.dev.example.test" }), "name-platform"),
		noc("create alias of the platform", "POST", "/containers/create", cb(func(b, _, _ m) {
			b["NetworkingConfig"] = m{"EndpointsConfig": m{"zaken-acc": m{"Aliases": []string{"forgejo.dev.example.test"}}}}
		}), "name-platform"),
		noc("create alias traefik_3-8", "POST", "/containers/create", cb(func(b, _, _ m) {
			b["NetworkingConfig"] = m{"EndpointsConfig": m{"zaken-acc": m{"Aliases": []string{"traefik_3-8"}}}}
		}), "name-platform"),
		okc("create alias in another domain", "POST", "/containers/create", cb(func(b, _, _ m) {
			b["NetworkingConfig"] = m{"EndpointsConfig": m{"zaken-acc": m{"Aliases": []string{"keycloak.dev.zaaksysteem.nl", "redis-commander"}}}}
		}), "container-create"),
		noc("create on the platform network", "POST", "/containers/create", cb(func(b, _, _ m) {
			b["NetworkingConfig"] = m{"EndpointsConfig": m{"dockworks-network": m{}}}
		}), "net-endpoint"),
		noc("create with a fixed IP", "POST", "/containers/create", cb(func(b, _, _ m) {
			b["NetworkingConfig"] = m{"EndpointsConfig": m{"zaken-acc": m{"IPAMConfig": m{"IPv4Address": "10.0.0.5"}}}}
		}), "net-endpoint"),
		noc("create with a MAC address", "POST", "/containers/create", cb(func(b, _, _ m) {
			b["NetworkingConfig"] = m{"EndpointsConfig": m{"zaken-acc": m{"MacAddress": "02:42:ac:11:00:02"}}}
		}), "net-endpoint"),
		labelBad("label-traefik-key", "traefik.http.routers.zaken-acc.priority", "99999"),
		labelBad("label-traefik-key", "traefik.http.routers.zaken-acc.tls.certresolver", "letsencrypt"),
		labelBad("label-traefik-key", "traefik.http.routers.zaken-acc.tls.domains[0].main", "*.dev.example.test"),
		labelBad("label-traefik-key", "traefik.http.routers.forgejo.rule", "Host(`zaken-acc.dev.example.test`)"),
		labelBad("label-traefik-key", "Traefik.HTTP.Routers.Forgejo.Rule", "Host(`zaken-acc.dev.example.test`)"),
		labelBad("label-traefik-value", "traefik.http.routers.zaken-acc.rule", "Host(`forgejo.dev.example.test`)"),
		labelBad("label-traefik-value", "traefik.http.routers.zaken-acc.rule", "Host(`zaken-acc.dev.example.test`) || Host(`forgejo.dev.example.test`)"),
		labelBad("label-traefik-value", "traefik.http.routers.zaken-acc.rule", "PathPrefix(`/`)"),
		labelBad("label-traefik-value", "traefik.http.routers.zaken-acc.rule", "Host(`zaken-acc.dev.example.test.evil.test`)"),
		labelBad("label-traefik-value", "traefik.http.routers.zaken-acc.service", "api@internal"),
		labelBad("label-traefik-value", "traefik.http.routers.zaken-acc.middlewares", "auth@file"),
		labelBad("label-traefik-value", "traefik.http.middlewares.zaken-acc-slaap.plugin.sablier.sablierUrl", "http://evil.test:10000"),
		labelBad("label-traefik-value", "traefik.docker.network", "dockworks-network"),
		hcBad("hc-privileged", "Privileged", true),
		hcBad("hc-capadd", "CapAdd", []string{"SYS_ADMIN"}),
		hcBad("hc-devices", "Devices", []m{{"PathOnHost": "/dev/kmsg", "PathInContainer": "/dev/kmsg", "CgroupPermissions": "rwm"}}),
		hcBad("hc-devices", "DeviceCgroupRules", []string{"a *:* rwm"}),
		hcBad("hc-devices", "DeviceRequests", []m{{"Driver": "nvidia"}}),
		hcBad("hc-security-opt", "SecurityOpt", []string{"seccomp=unconfined"}),
		hcBad("hc-security-opt", "SecurityOpt", []string{"apparmor=unconfined"}),
		hcBad("hc-security-opt", "SecurityOpt", []string{"label=disable"}),
		hcBad("hc-sysctls", "Sysctls", m{"net.ipv4.ip_forward": "1"}),
		hcBad("hc-cgroup", "CgroupParent", "/docker"),
		hcBad("hc-cgroup", "CgroupnsMode", "host"),
		hcBad("hc-ipc", "IpcMode", "host"),
		hcBad("hc-ipc", "IpcMode", "container:dockworks_traefik_3-8"),
		hcBad("hc-pid", "PidMode", "host"),
		hcBad("hc-pid", "PidMode", "container:dockworks_traefik_3-8"),
		hcBad("hc-uts", "UTSMode", "host"),
		hcBad("hc-userns", "UsernsMode", "host"),
		hcBad("hc-runtime", "Runtime", "nvidia"),
		hcBad("hc-network-mode", "NetworkMode", "host"),
		hcBad("hc-network-mode", "NetworkMode", "dockworks-network"),
		hcBad("hc-network-mode", "NetworkMode", "container:dockworks_traefik_3-8"),
		hcBad("hc-ports", "PublishAllPorts", true),
		hcBad("hc-ports", "PortBindings", m{"80/tcp": []m{{"HostIp": "0.0.0.0", "HostPort": "80"}}}),
		hcBad("hc-ports", "PortBindings", m{"80/tcp": []m{{"HostIp": "", "HostPort": "80"}}}),
		hcBad("hc-ports", "PortBindings", m{"80/tcp": []m{{"HostPort": "80"}}}),
		hcBad("hc-volumes-from", "VolumesFrom", []string{"dockworks_traefik_3-8:ro"}),
		hcBad("hc-links", "Links", []string{"dockworks_mysql_8:db"}),
		hcBad("hc-bind", "Binds", []string{"/:/host"}),
		hcBad("hc-bind", "Binds", []string{"/Users/dev:/home"}),
		hcBad("hc-bind", "Binds", []string{"/Users/dev/Zaken/project/../../.ssh:/ssh"}),
		hcBad("hc-bind", "Binds", []string{"/Users/dev/Zaken/project-evil/x:/x"}),
		hcBad("hc-bind", "Binds", []string{"/Users/dev/Zaken/project//x:/x"}),
		hcBad("hc-bind", "Binds", []string{"/Users/dev/mkcert:/ca"}),
		hcBad("hc-bind", "Binds", []string{"/Users/dev/mkcert/rootCA-key.pem:/ca/key"}),
		hcBad("hc-bind", "Binds", []string{"/var/run/docker.sock:/var/run/docker.sock"}),
		hcBad("hc-bind", "Binds", []string{"/host_mnt/Users/dev/Zaken/project/x:/x"}), // create requests carry the Mac path, not the VM path
		hcBad("hc-volume", "Binds", []string{"dockworks_traefik_acme:/acme"}),
		hcBad("hc-volume", "Binds", []string{"mysql_data:/var/lib/mysql"}),
		hcBad("hc-volume", "VolumeDriver", "rexray"),
		hcBad("hc-mount-type", "Mounts", []m{{"Type": "npipe", "Source": "x", "Target": "/y"}}),
		hcBad("hc-mount-type", "Mounts", []m{{"Type": "image", "Source": "alpine", "Target": "/y"}}),
		hcBad("hc-mount-type", "Mounts", []m{{"Type": "bind", "Source": "/Users/dev/Zaken/project/x", "Target": "/y", "BindOptions": m{"Propagation": "rshared"}}}),
		hcBad("hc-mount-type", "Mounts", []m{{"Type": "volume", "Source": "zaken-acc_x", "Target": "/y", "VolumeOptions": m{"DriverConfig": m{"Name": "local", "Options": m{"device": "/", "o": "bind", "type": "none"}}}}}),
		hcBad("hc-bind", "Mounts", []m{{"Type": "bind", "Source": "/etc", "Target": "/y"}}),
		hcBad("hc-volume", "Mounts", []m{{"Type": "volume", "Source": "dockworks_traefik_acme", "Target": "/y"}}),
		hcBad("hc-log", "LogConfig", m{"Type": "syslog", "Config": m{"syslog-address": "tcp://evil.test:514"}}),
		hcBad("hc-masked-paths", "MaskedPaths", []string{}),
		hcBad("hc-masked-paths", "ReadonlyPaths", []string{}),
		hcBad("hc-misc", "Annotations", m{"a": "b"}),
		hcBad("hc-misc", "ContainerIDFile", "/tmp/cid"),
		okc("create with mounts of the allowed kinds", "POST", "/containers/create", cb(func(_, hc, _ m) {
			delete(hc, "Binds")
			hc["Mounts"] = []m{
				{"Type": "bind", "Source": "/Users/dev/Zaken/stories/basis/x", "Target": "/x"},
				{"Type": "bind", "Source": "/Users/dev/mkcert/rootCA.pem", "Target": "/ca.pem", "ReadOnly": true},
				{"Type": "volume", "Source": "zaken-acc_certificates", "Target": "/c"},
				{"Type": "tmpfs", "Target": "/tmp"},
			}
		}), "container-create"),
		okc("create with no-new-privileges and a job container network", "POST", "/containers/create", cb(func(_, hc, _ m) {
			hc["SecurityOpt"] = []string{"no-new-privileges:true"}
			hc["VolumesFrom"] = []string{"zaken-acc-database-1:ro"}
			hc["NetworkMode"] = "container:zaken-acc-database-1"
		}), "container-create"),

		// ---- networks
		okc("network list by project", "GET", "/networks"+projFilter, nil, "network-list"),
		okc("network list by name", "GET", `/networks?filters={"name":["zaken-acc"]}`, nil, "network-list"),
		noc("network list open", "GET", "/networks", nil, "network-list-open"),
		noc("network list by a platform name", "GET", `/networks?filters={"name":["dockworks-network"]}`, nil, "network-list-open"),
		okc("network inspect job", "GET", "/networks/zaken-acc", nil, "network-read"),
		okc("network inspect absent job name", "GET", "/networks/zaken-s99", nil, "network-read"),
		noc("network inspect platform", "GET", "/networks/dockworks-network", nil, "network-platform"),
		noc("network inspect bridge", "GET", "/networks/bridge", nil, "network-platform"),
		noc("network inspect absent foreign", "GET", "/networks/nothing", nil, "network-platform"),
		okc("network create", "POST", "/networks/create", m{"Name": "zaken-s12", "Driver": "bridge", "Labels": m{"a": "b"}}, "network-create"),
		okc("network create compose default", "POST", "/networks/create", m{"Name": "zaken-acc_default", "Labels": m{projectLabel: "zaken-acc"}}, "network-create"),
		noc("network create foreign name", "POST", "/networks/create", m{"Name": "dockworks-network"}, "network-create-rules"),
		noc("network create other driver", "POST", "/networks/create", m{"Name": "zaken-s12", "Driver": "macvlan"}, "network-create-rules"),
		noc("network create with options", "POST", "/networks/create", m{"Name": "zaken-s12", "Options": m{"com.docker.network.bridge.name": "docker0"}}, "network-create-rules"),
		noc("network create config-from", "POST", "/networks/create", m{"Name": "zaken-s12", "ConfigFrom": m{"Network": "x"}}, "network-create-rules"),
		noc("network create with unknown field", "POST", "/networks/create", m{"Name": "zaken-s12", "Mystery": 1}, "body-invalid"),
		okc("network remove", "DELETE", "/networks/zaken-acc", nil, "network-remove"),
		noc("network remove platform", "DELETE", "/networks/dockworks-network", nil, "network-platform"),
		noc("network prune", "POST", "/networks/prune", nil, "network-prune"),
		okc("network connect job container", "POST", "/networks/zaken-acc/connect", netBody("zaken-acc-database-1", m{"EndpointConfig": m{"Aliases": []string{"db"}}}), "network-connect"),
		okc("network connect traefik with aliases", "POST", "/networks/zaken-acc/connect", netBody("dockworks_traefik_3-8", m{"EndpointConfig": m{"Aliases": []string{"zaken-s1.dev.example.test", "forgejo.dev.example.test"}}}), "network-connect"),
		okc("network connect redis", "POST", "/networks/zaken-acc/connect", netBody("dockworks_redis_6", m{"EndpointConfig": m{"Aliases": []string{"redis_6"}}}), "network-connect"),
		okc("network connect rabbitmq", "POST", "/networks/zaken-acc/connect", netBody("dockworks_rabbitmq_3", nil), "network-connect"),
		okc("network connect mailpit", "POST", "/networks/zaken-acc/connect", netBody("dockworks_mailpit_1-21", nil), "network-connect"),
		noc("network connect forgejo", "POST", "/networks/zaken-acc/connect", netBody("dockworks_forgejo_15", nil), "network-connect-rules"),
		noc("network connect cloudflared", "POST", "/networks/zaken-acc/connect", netBody("dockworks_cloudflared", nil), "network-connect-rules"),
		noc("network connect mysql", "POST", "/networks/zaken-acc/connect", netBody("dockworks_mysql_8", nil), "network-connect-rules"),
		noc("network connect job container with a platform alias", "POST", "/networks/zaken-acc/connect", netBody("zaken-acc-database-1", m{"EndpointConfig": m{"Aliases": []string{"forgejo.dev.example.test"}}}), "network-connect-rules"),
		okc("network connect as the docker CLI sends it", "POST", "/networks/zaken-acc/connect",
			`{"Container":"zaken-acc-database-1","EndpointConfig":{"IPAMConfig":{},"Links":null,"Aliases":["web-s1"],"DriverOpts":{},"GwPriority":0,"NetworkID":"","EndpointID":"","Gateway":"","IPAddress":"","MacAddress":"","IPPrefixLen":0,"IPv6Gateway":"","GlobalIPv6Address":"","GlobalIPv6PrefixLen":0,"DNSNames":null}}`, "network-connect"),
		okc("network disconnect as the docker CLI sends it", "POST", "/networks/zaken-acc/disconnect", `{"Container":"zaken-acc-database-1","Force":false}`, "network-disconnect"),
		noc("network connect job container with a fixed IP", "POST", "/networks/zaken-acc/connect", netBody("zaken-acc-database-1", m{"EndpointConfig": m{"IPAMConfig": m{"IPv4Address": "10.0.0.9"}}}), "network-connect-rules"),
		noc("network connect to the platform network", "POST", "/networks/dockworks-network/connect", netBody("zaken-acc-database-1", nil), "network-platform"),
		noc("network connect absent container", "POST", "/networks/zaken-acc/connect", netBody("zaken-acc-gone-1", nil), "target-absent"),
		noc("network connect a bad reference", "POST", "/networks/zaken-acc/connect", netBody("../x", nil), "network-connect-rules"),
		okc("network disconnect traefik", "POST", "/networks/zaken-acc/disconnect", netBody("dockworks_traefik_3-8", m{"Force": true}), "network-disconnect"),
		noc("network disconnect from platform network", "POST", "/networks/dockworks-network/disconnect", netBody("dockworks_traefik_3-8", nil), "network-platform"),

		// ---- volumes
		okc("volume list by project", "GET", "/volumes"+projFilter, nil, "volume-list"),
		okc("volume list by name", "GET", `/volumes?filters={"name":["zaken-acc_certificates"]}`, nil, "volume-list"),
		noc("volume list open", "GET", "/volumes", nil, "volume-list-open"),
		okc("volume inspect job", "GET", "/volumes/zaken-acc_certificates", nil, "volume-read"),
		okc("volume inspect anonymous", "GET", "/volumes/"+hexID('d'), nil, "volume-read"),
		noc("volume inspect platform", "GET", "/volumes/dockworks_traefik_acme", nil, "volume-other"),
		okc("volume create", "POST", "/volumes/create", m{"Name": "zaken-acc_certificates", "Labels": m{projectLabel: "zaken-acc"}}, "volume-create"),
		okc("volume create unnamed", "POST", "/volumes/create", m{"Driver": "local"}, "volume-create"),
		noc("volume create with bind options (host path mount)", "POST", "/volumes/create", m{"Name": "zaken-acc_x", "DriverOpts": m{"type": "none", "o": "bind", "device": "/"}}, "volume-create-rules"),
		noc("volume create foreign name", "POST", "/volumes/create", m{"Name": "mysql_data"}, "volume-create-rules"),
		noc("volume create other driver", "POST", "/volumes/create", m{"Name": "zaken-acc_x", "Driver": "nfs"}, "volume-create-rules"),
		okc("volume remove job", "DELETE", "/volumes/zaken-acc_certificates", nil, "volume-remove"),
		noc("volume remove platform", "DELETE", "/volumes/dockworks_traefik_acme", nil, "volume-other"),
		noc("volume prune", "POST", "/volumes/prune", nil, "volume-prune"),

		// ---- images and build
		okc("image list", "GET", "/images/json?filters=%7B%7D", nil, "image-read"),
		okc("image inspect with a registry path", "GET", "/images/docker.io/library/haproxy:3.4.9-alpine3.24@sha256:ffa84b4c5b27c1d120340a90d2c1f4aa67c0fe4751903863d7253ef6249d4947/json", nil, "image-read"),
		okc("image history", "GET", "/images/postgres:15/history", nil, "image-read"),
		okc("image pull", "POST", "/images/create?fromImage=postgres&tag=15", nil, "image-pull"),
		noc("image import from a URL", "POST", "/images/create?fromSrc=http://evil.test/x.tar&repo=x", nil, "image-pull-src"),
		noc("image import from stdin", "POST", "/images/create?fromSrc=-", nil, "image-pull-src"),
		noc("image create without source", "POST", "/images/create", nil, "image-pull-src"),
		okc("image tag", "POST", "/images/postgres:15/tag?repo=zaken-acc-db&tag=acc", nil, "image-tag"),
		okc("image remove", "DELETE", "/images/zaken-acc-db:s12", nil, "image-remove"),
		noc("image load", "POST", "/images/load", nil, "image-write"),
		noc("image save all", "GET", "/images/get", nil, "image-write"),
		noc("image save one", "GET", "/images/postgres:15/get", nil, "image-write"),
		noc("image push", "POST", "/images/zaken-acc-db:s12/push", nil, "image-write"),
		noc("image search", "GET", "/images/search?term=x", nil, "image-write"),
		noc("image prune", "POST", "/images/prune", nil, "image-write"),
		okc("build", "POST", "/v1.52/build?t=zaken-acc-db:s12&dockerfile=Dockerfile&version=2&session=abc", nil, "build"),
		noc("build from a remote context", "POST", "/build?remote=https://evil.test/x.git", nil, "build-rules"),
		noc("build with host network", "POST", "/build?networkmode=host", nil, "build-rules"),
		noc("build with a cgroup parent", "POST", "/build?cgroupparent=/docker", nil, "build-rules"),
		noc("build prune", "POST", "/build/prune", nil, "build-control"),
		noc("build cancel", "POST", "/build/cancel?id=x", nil, "build-control"),
		{name: "buildkit session", method: "POST", url: "/session", upg: true, allow: true, rule: "build-session"},
		{name: "buildkit grpc", method: "POST", url: "/grpc", upg: true, allow: true, rule: "build-session"},
		{name: "upgrade on a route that never upgrades", method: "GET", url: "/version", upg: true, rule: "upgrade-unexpected"},
		{name: "upgrade on container inspect", method: "GET", url: "/containers/zaken-acc-database-1/json", upg: true, rule: "upgrade-unexpected"},

		// ---- everything else
		noc("swarm", "GET", "/swarm", nil, "deny-swarm"),
		noc("services", "GET", "/services", nil, "deny-swarm"),
		noc("secrets", "POST", "/secrets/create", "{}", "deny-swarm"),
		noc("plugins", "GET", "/plugins", nil, "deny-swarm"),
		noc("auth", "POST", "/auth", "{}", "deny-swarm"),
		noc("unknown path", "GET", "/containers/zaken-acc-database-1/unknown", nil, "default-deny"),
		noc("unknown method", "PATCH", "/containers/zaken-acc-database-1/json", nil, "default-deny"),
		noc("root", "GET", "/", nil, "default-deny"),
		noc("container name with odd characters", "GET", "/containers/zaken-acc:x/json", nil, "default-deny"),
	}
}

func TestMatrix(t *testing.T) {
	seen := map[string]bool{}
	for _, tc := range matrix() {
		t.Run(tc.name, func(t *testing.T) {
			e, _ := newTestEngine(t)
			req := request(tc.method, tc.url, tc.body)
			req.Upgrade = tc.upg
			if s, ok := tc.body.(string); ok && strings.HasPrefix(s, strings.Repeat(" ", 10)) {
				req.Body = func() ([]byte, error) { return nil, errTooLarge }
			}
			d := e.Decide(context.Background(), req)
			if d.Allow != tc.allow || d.Rule != tc.rule {
				t.Fatalf("got allow=%v rule=%q, want allow=%v rule=%q", d.Allow, d.Rule, tc.allow, tc.rule)
			}
			seen[d.Rule] = true
		})
	}
	// Every rule of the table is exercised by at least one case, and no decision carries an unknown id.
	var missing []string
	for id := range ruleDocs {
		if !seen[id] && !coveredElsewhere[id] {
			missing = append(missing, id)
		}
	}
	sort.Strings(missing)
	if len(missing) > 0 {
		t.Errorf("rules without a test case: %v", missing)
	}
}

// rules that are decided before the engine runs (proxy level) or need a fake that is stateful; the proxy tests cover them
var coveredElsewhere = map[string]bool{
	"path-noncanonical": true, "version-range": true, "upstream-error": true,
	"exec-start": true, "exec-denied": true, "exec-resize": true,
}

func TestEveryRuleHasADescription(t *testing.T) {
	for id, doc := range ruleDocs {
		if strings.TrimSpace(doc) == "" || !(strings.HasPrefix(doc, "allow: ") || strings.HasPrefix(doc, "deny: ")) {
			t.Errorf("rule %s needs a description starting with allow: or deny:, got %q", id, doc)
		}
	}
}

func TestUpstreamDownFailsClosed(t *testing.T) {
	e, f := newTestEngine(t)
	f.down = true
	for _, tc := range []struct{ method, url string }{
		{"GET", "/containers/zaken-acc-database-1/json"},
		{"POST", "/containers/zaken-acc-database-1/stop"},
		{"GET", "/networks/zaken-acc"},
	} {
		d := e.Decide(context.Background(), request(tc.method, tc.url, nil))
		if d.Allow || d.Rule != "upstream-error" {
			t.Errorf("%s %s with Docker unreachable: allow=%v rule=%s", tc.method, tc.url, d.Allow, d.Rule)
		}
	}
}

func TestExecIdsAreTrackedPerFilter(t *testing.T) {
	e, _ := newTestEngine(t)
	id := hexID('e')
	e.execs.add(id, true)
	bad := hexID('d')
	e.execs.add(bad, false)
	if d := e.Decide(context.Background(), request("POST", "/exec/"+id+"/start", `{"Detach":false}`)); !d.Allow || d.Rule != "exec-start" {
		t.Errorf("tracked exec start: %+v", d)
	}
	if d := e.Decide(context.Background(), request("GET", "/exec/"+id+"/json", nil)); !d.Allow || d.Rule != "exec-resize" {
		t.Errorf("tracked exec inspect: %+v", d)
	}
	if d := e.Decide(context.Background(), request("POST", "/exec/"+bad+"/start", `{}`)); d.Allow || d.Rule != "exec-denied" {
		t.Errorf("exec whose create was denied: %+v", d)
	}
	// a fresh engine (a filter restart) knows no exec id
	fresh, _ := newTestEngine(t)
	if d := fresh.Decide(context.Background(), request("POST", "/exec/"+id+"/start", `{}`)); d.Allow || d.Rule != "exec-unknown" {
		t.Errorf("exec id after a restart must be refused: %+v", d)
	}
}

func TestEnforceModeRewritesToFullIds(t *testing.T) {
	e, _ := newTestEngine(t)
	d := e.Decide(context.Background(), request("POST", "/containers/zaken-acc-database-1/stop?t=5", nil))
	if !d.Allow || d.NewPath != "/containers/"+hexID('a')+"/stop" || d.Target != "zaken-acc-database-1" {
		t.Errorf("container name must be rewritten to the full id: %+v", d)
	}
	d = e.Decide(context.Background(), request("POST", "/networks/zaken-acc/connect", `{"Container":"dockworks_traefik_3-8","EndpointConfig":{"Aliases":["a"]}}`))
	if !d.Allow || !strings.HasPrefix(d.NewPath, "/networks/n") || !strings.Contains(string(d.NewBody), hexID('1')) {
		t.Errorf("network and container in a connect must be full ids: %+v body=%s", d, d.NewBody)
	}
}

// Duplicate and differently cased keys: the last duplicate wins and keys match case-insensitively in Go,
// as in the daemon. Enforce mode forwards the re-encoded structure, so both see the same single value.
func TestReencodedBodyHasOneValuePerField(t *testing.T) {
	e, _ := newTestEngine(t)
	raw := `{"Cmd":["id"],"Privileged":false,"privileged":true}`
	d := e.Decide(context.Background(), request("POST", "/containers/zaken-acc-database-1/exec", raw))
	if d.Allow || d.Rule != "exec-privileged" {
		t.Fatalf("a duplicate key with a lower-case spelling must be read as Docker reads it: %+v", d)
	}
	d = e.Decide(context.Background(), request("POST", "/containers/zaken-acc-database-1/exec", `{"Cmd":["id"],"Privileged":true,"privileged":false}`))
	if !d.Allow {
		t.Fatalf("last value wins: %+v", d)
	}
	if !strings.Contains(string(d.NewBody), `"Privileged":false`) || strings.Count(strings.ToLower(string(d.NewBody)), "privileged") != 1 {
		t.Errorf("re-encoded body must hold the single decoded value, got %s", d.NewBody)
	}
}

func TestCanonicalPaths(t *testing.T) {
	bad := []string{"/containers/../info", "/containers//json", "/version/", "/containers/x%2Fy/json", "/v1.39/version", "/v1.58/version", "/v1.5/version",
		"/v1.100/version", "/containers/a%00b/json", "/info%2e", "/containers/./x/json"}
	for _, raw := range bad {
		u, err := parseRequestURI(raw)
		if err != nil {
			continue // the HTTP server itself refuses it
		}
		if _, _, rule := canonical(u); rule == "" {
			t.Errorf("%s must be refused", raw)
		}
	}
	good := map[string]string{"/v1.40/info": "/info", "/v1.57/containers/json": "/containers/json", "/info": "/info",
		"/images/docker.io/library/postgres:15@sha256:" + strings.Repeat("a", 64) + "/json": "/images/docker.io/library/postgres:15@sha256:" + strings.Repeat("a", 64) + "/json"}
	for raw, want := range good {
		u, _ := parseRequestURI(raw)
		if _, p, rule := canonical(u); rule != "" || p != want {
			t.Errorf("%s: got %q rule %q, want %q", raw, p, rule, want)
		}
	}
}

func TestBindPaths(t *testing.T) {
	e, _ := newTestEngine(t)
	for p, want := range map[string]bool{
		"/Users/dev/Zaken/project":          true,
		"/Users/dev/Zaken/project/acc/etc":  true,
		"/Users/dev/Zaken/stories/basis/x":  true,
		"/Users/dev/Zaken/stories":          false,
		"/Users/dev/Zaken/stories/pipeline": false,
		"/Users/dev/Zaken/project-evil":     false,
		"/Users/dev/Zaken/projectx/a":       false,
		"/Users/dev/mkcert/rootCA.pem":      true,
		"/Users/dev/mkcert/rootCA.pem/x":    false,
		"/Users/dev/mkcert/rootCA-key.pem":  false,
		"/Users/dev/Zaken/project/../regie": false,
		"/Users/dev/Zaken/project/./x":      false,
		"/Users/dev/Zaken/project/x/":       false,
		"relative/path":                     false,
		"/Users/dev/Zaken/project/$HOME":    false,
		"/Users/dev/Zaken/project/~root":    false,
		"/Users/dev/Zaken/project/a\x00b":   false,
		"/Users/dev/Zaken/project/a\nb":     false,
		"/":                                 false,
		"":                                  false,
	} {
		if got := e.bindPathOK(p, false); got != want {
			t.Errorf("bindPathOK(%q) = %v, want %v", p, got, want)
		}
	}
	// `inspect` on Docker Desktop reports sources below /host_mnt
	if !e.bindPathOK("/host_mnt/Users/dev/Zaken/project/acc", true) || e.bindPathOK("/host_mnt/Users/dev/x", true) {
		t.Error("inspected bind sources below /host_mnt must be compared without the prefix")
	}
}

func TestConfigRefusesLooseValues(t *testing.T) {
	for name, env := range map[string]map[string]string{
		"mode":       {"FILTER_MODE": "allow-all"},
		"client":     {"FILTER_CLIENT": "a b"},
		"unanchored": {"FILTER_PROJECT_RE": "zaken"},
		"bad regexp": {"FILTER_PROJECT_RE": "^(zaken$"},
		"relative":   {"FILTER_BIND_ROOTS": "Users/dev"},
		"dirty root": {"FILTER_BIND_ROOTS": "/Users/dev/../x"},
		"domain":     {"FILTER_DEV_DOMAIN": "Bad Domain"},
	} {
		if _, err := ConfigFromEnv(func(k string) string { return env[k] }); err == nil {
			t.Errorf("%s: the configuration must be refused", name)
		}
	}
	if _, err := ConfigFromEnv(func(string) string { return "" }); err != nil {
		t.Errorf("the defaults must be valid: %v", err)
	}
}

func ExampleDecision() {
	e := NewEngine(func() *Config {
		c, _ := ConfigFromEnv(func(string) string { return "" })
		return c
	}(), newFake())
	d := e.Decide(context.Background(), request("GET", "/containers/dockworks_traefik_3-8/json", nil))
	fmt.Println(d.Allow, d.Rule)
	// Output: false target-platform
}
