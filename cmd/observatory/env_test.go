package main

import (
	"encoding/json"
	"strings"
	"testing"
)

const (
	varFoo   = `{"id":"e1","name":"FOO","kind":"env","tags":{},"value":"bar-plain","hosts":[],"updatedAt":"2026-11-19T13:50:00Z","updatedBy":{"id":"u1","name":"Ada Lovelace"},"canEdit":true,"canDelete":true}`
	varToken = `{"id":"e2","name":"TOKEN","kind":"secret","tags":{},"hosts":[],"updatedAt":"2026-11-19T11:00:00Z","updatedBy":{"id":"u1","name":"Ada Lovelace"},"canEdit":true,"canDelete":true}`
	varGH    = `{"id":"e3","name":"GH_TOKEN","kind":"secret","tags":{"team":"backend"},"hosts":["api.github.com","github.com"],"updatedAt":"2026-11-10T09:00:00Z","updatedBy":{"id":"u2","name":"Grace Hopper"},"canEdit":true,"canDelete":true}`
	varsBody = `{"vars":[` + varFoo + `,` + varToken + `,` + varGH + `]}`
	envRoute = "/api/accounts/a1/env"
)

func varHub(t *testing.T, vars string) (*fakeHub, *cli, func() string, func() string) {
	h := newFakeHub(t)
	meOneOrg(h)
	h.on("GET "+envRoute, 200, vars)
	c, out, errb := newTestCLI(t, h)
	return h, c, out.String, errb.String
}

func body(t *testing.T, r recorded) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(r.Body), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestVarListGolden(t *testing.T) {
	_, c, out, errb := varHub(t, varsBody)
	if code := run(c, []string{"var", "list"}); code != 0 {
		t.Fatal(code, errb())
	}
	golden(t, "var-list.golden", out())
	if strings.Contains(out(), "e2") {
		t.Error("IDs in list")
	}
}

func TestVarListEscapesControlCharacters(t *testing.T) {
	evil := strings.Replace(varFoo, `"value":"bar-plain"`, `"value":"\u001b]0;pwned\u0007\u001b[31mred"`, 1)
	_, c, out, errb := varHub(t, `{"vars":[`+evil+`]}`)
	if code := run(c, []string{"var", "list"}); code != 0 {
		t.Fatal(code, errb())
	}
	if strings.ContainsAny(out(), "\x1b\x07") || !strings.Contains(out(), "?]0;pwned??[31mred") {
		t.Errorf("table %q", out())
	}
	if code := run(c, []string{"var", "list", "--json"}); code != 0 || !strings.Contains(out(), `\u001b[31mred`) {
		t.Errorf("--json must stay unchanged: %q", out())
	}
}

func TestVarSetSecretOnlyFromStdin(t *testing.T) {
	h, c, _, errb := varHub(t, `{"vars":[]}`)
	h.on("POST "+envRoute, 201, `{"id":"e9"}`)
	if code := run(c, []string{"var", "set", "TOKEN", "--secret", "--value", "x"}); code != 2 {
		t.Fatal(code, errb())
	}
	if len(h.reqs) != 0 {
		t.Fatalf("requests sent: %v", h.reqs)
	}
	c.stdin = strings.NewReader("s3cret-dummy\n")
	if code := run(c, []string{"var", "set", "TOKEN", "--secret"}); code != 0 {
		t.Fatal(code, errb())
	}
	b := body(t, h.calls("POST " + envRoute)[0])
	if b["value"] != "s3cret-dummy" || b["kind"] != "secret" || b["name"] != "TOKEN" || b["tags"] != nil {
		t.Errorf("body %v", b)
	}
}

func TestVarSetUpsert(t *testing.T) {
	h, c, out, errb := varHub(t, varsBody)
	h.on("PATCH "+envRoute+"/e1", 204, "")
	if code := run(c, []string{"var", "set", "FOO", "--value", "baz"}); code != 0 {
		t.Fatal(code, errb())
	}
	if got, want := h.calls("PATCH " + envRoute + "/e1")[0].Body, `{"value":"baz","kind":"env"}`; got != want {
		t.Errorf("body %s", got)
	}
	if out() != "Set FOO.\n" {
		t.Errorf("stdout %q", out())
	}
	if code := run(c, []string{"var", "set", "FOO", "--value", "baz", "--host", "a.example", "--host", "b.example"}); code != 0 {
		t.Fatal(code, errb())
	}
	if got, want := h.calls("PATCH " + envRoute + "/e1")[1].Body, `{"value":"baz","kind":"env","hosts":["a.example","b.example"]}`; got != want {
		t.Errorf("body %s", got)
	}
}

func TestVarSetRefusesPlainOverSecret(t *testing.T) {
	h, c, _, errb := varHub(t, varsBody)
	if code := run(c, []string{"var", "set", "TOKEN", "--value", "x"}); code != 2 {
		t.Fatal(code, errb())
	}
	if len(h.calls("PATCH "+envRoute+"/e2")) != 0 {
		t.Error("PATCH sent")
	}
}

func TestSecretNeverEchoed(t *testing.T) {
	h, c, out, errb := varHub(t, `{"vars":[]}`)
	h.on("POST "+envRoute, 201, `{"id":"e9"}`)
	c.stdin = strings.NewReader("s3cret-dummy\n")
	if code := run(c, []string{"var", "set", "TOKEN", "--secret"}); code != 0 {
		t.Fatal(code, errb())
	}
	h.on("POST "+envRoute, 400, `{"error":"invalid name"}`)
	c.stdin = strings.NewReader("s3cret-dummy\n")
	if code := run(c, []string{"var", "set", "bad-name", "--secret"}); code != 1 {
		t.Fatal(code, errb())
	}
	c.stdin = strings.NewReader("s3cret-dummy\n")
	if code := run(c, []string{"var", "set", "TOKEN2", "--secret", "--json"}); code != 1 {
		t.Fatal(code, errb())
	}
	if strings.Contains(out(), "s3cret-dummy") || strings.Contains(errb(), "s3cret-dummy") {
		t.Errorf("secret echoed: stdout %q stderr %q", out(), errb())
	}
}

func TestVarDeleteConfirms(t *testing.T) {
	h, c, _, errb := varHub(t, varsBody)
	h.on("DELETE "+envRoute+"/e2", 204, "")
	if code := run(c, []string{"var", "delete", "TOKEN"}); code != 2 {
		t.Fatal(code, errb())
	}
	if len(h.calls("DELETE "+envRoute+"/e2")) != 0 {
		t.Fatal("DELETE without confirmation")
	}
	if code := run(c, []string{"var", "delete", "TOKEN", "--yes"}); code != 0 {
		t.Fatal(code, errb())
	}
	if len(h.calls("DELETE "+envRoute+"/e2")) != 1 {
		t.Error("no DELETE")
	}
	if code := run(c, []string{"var", "delete", "NOPE", "--yes"}); code != 5 {
		t.Fatal(code, errb())
	}
}

func TestVarSetTags(t *testing.T) {
	h, c, out, errb := varHub(t, varsBody)
	h.on("POST "+envRoute, 201, `{"id":"e9"}`)
	if code := run(c, []string{"var", "set", "REGION", "--tag", "team=backend", "--value", "eu"}); code != 0 {
		t.Fatal(code, errb())
	}
	if got, want := h.calls("POST " + envRoute)[0].Body, `{"name":"REGION","value":"eu","kind":"env","hosts":[],"tags":{"team":"backend"}}`; got != want {
		t.Errorf("body %s", got)
	}
	if out() != "Set REGION.\n" {
		t.Errorf("stdout %q", out())
	}
	if code := run(c, []string{"var", "set", "FOO", "--tag", "a=b", "--value", "x"}); code != 2 || !strings.Contains(errb(), "tag set var FOO") {
		t.Errorf("tags on an existing variable: %d %q", code, errb())
	}
}
