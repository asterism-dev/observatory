package main

import (
	"strings"
	"testing"
)

func TestTagSetAndShow(t *testing.T) {
	h, c, out, errb := vmHub(t, oneNode)
	h.on("PUT /api/accounts/a1/vms/v2/tags", 200, `{"id":"v2","tags":{"env":"prod","owner":"ops"}}`)
	mustRun(t, c, errb, 0, "tag", "show", "vm", "web")
	if out() != "KEY   VALUE\nenv   prod\nteam  web\n" {
		t.Errorf("stdout %q", out())
	}
	mustRun(t, c, errb, 0, "tag", "set", "vm", "web", "env=prod", "owner=ops")
	if got := h.calls("PUT /api/accounts/a1/vms/v2/tags")[0].Body; got != `{"tags":{"env":"prod","owner":"ops"}}` {
		t.Errorf("body %s", got)
	}
	mustRun(t, c, errb, 0, "tag", "set", "vm", "web")
	if got := h.calls("PUT /api/accounts/a1/vms/v2/tags")[1].Body; got != `{"tags":{}}` {
		t.Errorf("clear body %s", got)
	}
	mustRun(t, c, errb, 2, "tag", "set", "vm", "web", "novalue")
	mustRun(t, c, errb, 2, "tag", "show", "team", "web")
	mustRun(t, c, errb, 2, "vm", "create", "x", "--tag", "=v")
	if !strings.Contains(out(), "Tags of VM web set to env=prod, owner=ops.") {
		t.Errorf("stdout %q", out())
	}
}
