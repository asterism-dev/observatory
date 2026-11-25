package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
)

type envVarJSON struct {
	ID        string            `json:"id"`
	Name      string            `json:"name"`
	Kind      string            `json:"kind"`
	Tags      map[string]string `json:"tags"`
	Value     *string           `json:"value,omitempty"`
	Hosts     []string          `json:"hosts"`
	UpdatedAt time.Time         `json:"updatedAt"`
	UpdatedBy ref               `json:"updatedBy"`
}

func varCommands() []command {
	return []command{
		{"var list", "", "list variables and secrets", cmdVarList},
		{"var set", "<name> [--secret] [--host H]... [--tag k=v]... [--value V | --from-file F]", "create or update a variable (secrets from stdin or --from-file)", cmdVarSet},
		{"var delete", "<name>", "delete a variable", cmdVarDelete},
	}
}

func (c *cli) varList() ([]envVarJSON, json.RawMessage, error) {
	path, err := c.accountPath("/env")
	if err != nil {
		return nil, nil, err
	}
	var raw json.RawMessage
	if err := c.call(http.MethodGet, path, nil, &raw); err != nil {
		return nil, nil, err
	}
	var l struct{ Vars []envVarJSON }
	if err := json.Unmarshal(raw, &l); err != nil {
		return nil, nil, err
	}
	return l.Vars, raw, nil
}

func (c *cli) lookupVar(name string) (envVarJSON, bool, error) {
	l, _, err := c.varList()
	if err != nil {
		return envVarJSON{}, false, err
	}
	for _, v := range l {
		if v.Name == name {
			return v, true, nil
		}
	}
	return envVarJSON{}, false, nil
}

func (c *cli) findVar(name string) (envVarJSON, error) {
	v, ok, err := c.lookupVar(name)
	if err == nil && !ok {
		err = notFoundf("variable %s not found", name)
	}
	return v, err
}

func varValueCell(v envVarJSON) string {
	val := "••••••"
	if v.Value != nil {
		val = *v.Value
	}
	if len(v.Hosts) > 0 {
		val += " → " + strings.Join(v.Hosts, ", ")
	}
	return val
}

func cmdVarList(c *cli, args []string) error {
	if _, err := c.parse(c.flags("var list"), args, 0, 0); err != nil {
		return err
	}
	l, raw, err := c.varList()
	if err != nil {
		return err
	}
	rows := make([][]string, len(l))
	for i, v := range l {
		rows[i] = []string{v.Name, v.Kind, varValueCell(v), ago(c.now(), v.UpdatedAt)}
	}
	return c.emit(raw, []string{"name", "kind", "value", "updated"}, rows)
}

type stringList []string

func (l *stringList) String() string { return strings.Join(*l, ",") }

func (l *stringList) Set(s string) error { *l = append(*l, s); return nil }

func cmdVarSet(c *cli, args []string) error {
	fs := c.flags("var set")
	tags := addTagFlag(fs)
	secret := fs.Bool("secret", false, "store as a secret (value from stdin or --from-file)")
	var hosts stringList
	fs.Var(&hosts, "host", "only inject for requests to this `HOST` (repeatable)")
	var value string
	valueSet := false
	fs.Func("value", "plain value `V` (not for secrets)", func(v string) error { value, valueSet = v, true; return nil })
	fromFile := fs.String("from-file", "", "read the value from file `F` (- = stdin)")
	pos, err := c.parse(fs, args, 1, 1)
	if err != nil {
		return err
	}
	name := pos[0]
	switch {
	case valueSet && *secret:
		return usagef("secret values are read from stdin or --from-file")
	case valueSet && *fromFile != "":
		return usagef("--value cannot be combined with --from-file")
	}
	old, exists, err := c.lookupVar(name)
	if err != nil {
		return err
	}
	// Re-sending a secret as plain would put its value in argv and the API refuses it anyway.
	if exists && old.Kind == "secret" && !*secret {
		return usagef("%s is a secret: use --secret and pass the value on stdin or --from-file", name)
	}
	if !valueSet {
		if value, err = c.secret("Value for "+name+": ", *fromFile); err != nil {
			return err
		}
	}
	kind := "env"
	if *secret {
		kind = "secret"
	}
	var raw json.RawMessage
	var path string
	if exists {
		if len(tags) > 0 {
			return usagef("%s exists: change its tags with observatory tag set var %s", name, name)
		}
		if path, err = c.accountPath("/env/" + old.ID); err != nil {
			return err
		}
		body := struct {
			Value string    `json:"value"`
			Kind  string    `json:"kind"`
			Hosts *[]string `json:"hosts,omitempty"`
		}{Value: value, Kind: kind}
		if len(hosts) > 0 {
			body.Hosts = (*[]string)(&hosts)
		}
		err = c.call(http.MethodPatch, path, body, nil)
	} else {
		if path, err = c.accountPath("/env"); err != nil {
			return err
		}
		err = c.call(http.MethodPost, path, struct {
			Name  string            `json:"name"`
			Value string            `json:"value"`
			Kind  string            `json:"kind"`
			Hosts []string          `json:"hosts"`
			Tags  map[string]string `json:"tags,omitempty"`
		}{name, value, kind, append([]string{}, hosts...), tags}, &raw)
	}
	if err != nil {
		return err
	}
	return c.done(raw, "Set %s.", name)
}

func cmdVarDelete(c *cli, args []string) error {
	pos, err := c.parse(c.flags("var delete"), args, 1, 1)
	if err != nil {
		return err
	}
	v, err := c.findVar(pos[0])
	if err != nil {
		return err
	}
	if err := c.confirm(fmt.Sprintf("Delete %s?", v.Name)); err != nil {
		return err
	}
	path, err := c.accountPath("/env/" + v.ID)
	if err != nil {
		return err
	}
	if err := c.call(http.MethodDelete, path, nil, nil); err != nil {
		return err
	}
	return c.done(nil, "Deleted %s.", v.Name)
}
