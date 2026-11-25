package main

import (
	"strings"
)

type ref struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

func pick(kind, key string, items []ref) (ref, error) {
	for _, it := range items {
		if it.ID == key {
			return it, nil
		}
	}
	var ids []string
	var found ref
	for _, it := range items {
		if it.Name == key {
			found, ids = it, append(ids, it.ID)
		}
	}
	switch len(ids) {
	case 0:
		return found, notFoundf("%s %q not found", kind, key)
	case 1:
		return found, nil
	}
	return ref{}, usagef("%s %q is ambiguous: %s; use the ID", kind, key, strings.Join(ids, ", "))
}
