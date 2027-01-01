package main

import (
	"context"
	"encoding/json"
	"os"
	"testing"
)

// TestExistingContainersPassTheCreateRules checks real containers against the create rules, so a rule that
// would refuse what the stacks already run shows up before the filter is switched on. Opt in with
//
//	docker ps -aq | xargs docker inspect > inspect.json
//	FILTER_INSPECT_FIXTURE=inspect.json FILTER_BIND_ROOTS=... FILTER_BIND_FILES=... FILTER_DEV_DOMAIN=... go test -run Existing -v
//
// (the configuration is read from the same FILTER_* variables the filter uses). Not part of the normal run.
func TestExistingContainersPassTheCreateRules(t *testing.T) {
	path := os.Getenv("FILTER_INSPECT_FIXTURE")
	if path == "" {
		t.Skip("set FILTER_INSPECT_FIXTURE to a file with `docker inspect` output")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var docs []inspectDoc
	if err := json.Unmarshal(raw, &docs); err != nil {
		t.Fatal(err)
	}
	cfg, err := ConfigFromEnv(os.Getenv)
	if err != nil {
		t.Fatal(err)
	}
	e := NewEngine(cfg, newFake())
	ds := &DockerSocket{}
	checked := 0
	for i := range docs {
		c := ds.toContainer(&docs[i])
		if !cfg.ProjectRE.MatchString(c.Project) {
			continue
		}
		checked++
		call := &call{e: e, ctx: context.Background()}
		problems := []string{}
		if rule := e.hostConfigRule(call, &c.HostConfig, true); rule != "" {
			problems = append(problems, "hostconfig: "+rule)
		}
		if rule := e.labelRule(c.Labels); rule != "" {
			problems = append(problems, "labels: "+rule)
		}
		for _, n := range c.Names {
			if e.platformName(n) {
				problems = append(problems, "name or alias is a platform name: "+n)
			}
		}
		for net := range docs[i].NetworkSettings.Networks {
			if !cfg.NetworkRE.MatchString(net) {
				problems = append(problems, "network: "+net)
			}
		}
		if !cfg.NameRE.MatchString(c.Name) {
			problems = append(problems, "container name does not match the job name pattern: "+c.Name)
		}
		for _, p := range problems {
			t.Errorf("%s: %s", c.Name, p)
		}
	}
	t.Logf("%d job containers checked of %d", checked, len(docs))
}
