package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
)

// tagFlags collects repeatable key=value flags or arguments into resource tags.
type tagFlags map[string]string

func (t tagFlags) String() string { return tagsLabel(t) }

func (t tagFlags) Set(s string) error {
	k, v, ok := strings.Cut(s, "=")
	if !ok || k == "" {
		return fmt.Errorf("tag %q: use key=value", s)
	}
	t[k] = v
	return nil
}

func addTagFlag(fs *flag.FlagSet) tagFlags {
	t := tagFlags{}
	fs.Var(t, "tag", "resource tag `key=value` (repeatable)")
	return t
}

func tagsLabel(tags map[string]string) string {
	pairs := make([]string, 0, len(tags))
	for _, k := range slices.Sorted(maps.Keys(tags)) {
		pairs = append(pairs, k+"="+tags[k])
	}
	return orDash(strings.Join(pairs, ", "))
}

func tagCommands() []command {
	return []command{
		{"tag show", "vm|disk|network|node|image|var|integration <name>", "show a resource's tags", cmdTagShow},
		{"tag set", "vm|disk|network|node|image|var|integration <name> [key=value]...", "replace a resource's tags (none: clear them)", cmdTagSet},
	}
}

type tagged struct {
	path, label string
	tags        map[string]string
}

// findTagged looks a resource of the current account up by kind and name; its path is the account-relative one.
func (c *cli) findTagged(kind, key string) (tagged, error) {
	switch kind {
	case "vm":
		v, err := c.findVM(key)
		return tagged{"/vms/" + v.ID, "VM " + v.Name, v.Tags}, err
	case "disk":
		d, err := c.findDisk(key)
		return tagged{"/disks/" + d.ID, "disk " + d.Name, d.Tags}, err
	case "network":
		n, err := c.findNetwork(key)
		return tagged{"/networks/" + n.ID, "network " + n.Name, n.Tags}, err
	case "node":
		n, err := c.findNode(key)
		return tagged{"/nodes/" + n.ID, "node " + n.Name, n.Tags}, err
	case "image":
		img, _, _, err := c.findImage(key)
		if err == nil && img.Platform {
			err = usagef("the platform image is read-only")
		}
		return tagged{"/images/" + img.ID, "image " + img.Ref, img.Tags}, err
	case "var":
		v, err := c.findVar(key)
		return tagged{"/env/" + v.ID, v.Name, v.Tags}, err
	case "integration":
		v, err := c.findIntegration(key)
		return tagged{"/integrations/" + v.ID, "integration " + v.Kind, v.Tags}, err
	}
	return tagged{}, usagef("unknown kind %q: use vm, disk, network, node, image, var or integration", kind)
}

func cmdTagShow(c *cli, args []string) error {
	pos, err := c.parse(c.flags("tag show"), args, 2, 2)
	if err != nil {
		return err
	}
	t, err := c.findTagged(pos[0], pos[1])
	if err != nil {
		return err
	}
	if c.g.json {
		b, err := json.Marshal(cmpOrEmpty(t.tags))
		if err != nil {
			return err
		}
		return c.printJSON(b)
	}
	rows := make([][]string, 0, len(t.tags))
	for _, k := range slices.Sorted(maps.Keys(t.tags)) {
		rows = append(rows, []string{k, t.tags[k]})
	}
	return c.emit(nil, []string{"key", "value"}, rows)
}

func cmdTagSet(c *cli, args []string) error {
	pos, err := c.parse(c.flags("tag set"), args, 2, -1)
	if err != nil {
		return err
	}
	tags := tagFlags{}
	for _, p := range pos[2:] {
		if err := tags.Set(p); err != nil {
			return usagef("%v", err)
		}
	}
	t, err := c.findTagged(pos[0], pos[1])
	if err != nil {
		return err
	}
	path, err := c.accountPath(t.path + "/tags")
	if err != nil {
		return err
	}
	var raw json.RawMessage
	if err := c.call(http.MethodPut, path, map[string]map[string]string{"tags": tags}, &raw); err != nil {
		return err
	}
	return c.done(raw, "Tags of %s set to %s.", t.label, tagsLabel(tags))
}

func cmpOrEmpty(m map[string]string) map[string]string {
	if m == nil {
		return map[string]string{}
	}
	return m
}
