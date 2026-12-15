package core

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

//go:embed metrics.json
var catalogJSON []byte

type CatalogEntry struct {
	Name       string
	Unit       string
	Kind       string
	Owner      string
	Dimensions []string
}

const PlatformOwner = "platform"

var Metrics = mustParseCatalog(catalogJSON)

var (
	metricNameRe = regexp.MustCompile(`^[a-z][a-z0-9_]*(\.[a-z][a-z0-9_]*)?$`)
	wordRe       = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
)

var metricKinds = []string{"sum", "gauge", "distinct"}

func inCatalog(metric string) bool {
	_, ok := Metrics[metric]
	return ok
}

func mustParseCatalog(raw []byte) map[string]CatalogEntry {
	c, err := ParseCatalog(raw)
	if err != nil {
		panic("metrics.json: " + err.Error())
	}
	return c
}

func ParseCatalog(raw []byte) (map[string]CatalogEntry, error) {
	var entries []struct {
		Name       *string   `json:"name"`
		Unit       *string   `json:"unit"`
		Kind       *string   `json:"kind"`
		Owner      *string   `json:"owner"`
		Dimensions *[]string `json:"dimensions"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&entries); err != nil {
		return nil, err
	}
	catalog := make(map[string]CatalogEntry, len(entries))
	for i, e := range entries {
		if e.Name == nil || e.Unit == nil || e.Kind == nil || e.Owner == nil || e.Dimensions == nil {
			return nil, fmt.Errorf("entry %d: name, unit, kind, owner and dimensions are required", i)
		}
		m := CatalogEntry{Name: *e.Name, Unit: *e.Unit, Kind: *e.Kind, Owner: *e.Owner, Dimensions: *e.Dimensions}
		if err := m.validate(); err != nil {
			return nil, fmt.Errorf("entry %d (%s): %w", i, m.Name, err)
		}
		if _, dup := catalog[m.Name]; dup {
			return nil, fmt.Errorf("entry %d: %s is listed twice", i, m.Name)
		}
		catalog[m.Name] = m
	}
	return catalog, nil
}

func (m CatalogEntry) validate() error {
	switch {
	case !metricNameRe.MatchString(m.Name):
		return errors.New("name must match " + metricNameRe.String())
	case !wordRe.MatchString(m.Unit):
		return errors.New("unit must match " + wordRe.String())
	case !slices.Contains(metricKinds, m.Kind):
		return fmt.Errorf("kind must be one of %v", metricKinds)
	case !wordRe.MatchString(m.Owner):
		return errors.New("owner must match " + wordRe.String())
	case m.Owner == PlatformOwner && strings.Contains(m.Name, "."):
		return errors.New("a platform metric has no dot in its name")
	case m.Owner != PlatformOwner && !strings.HasPrefix(m.Name, m.Owner+"."):
		return fmt.Errorf("a metric of app %s is named %s.<name>", m.Owner, m.Owner)
	}
	seen := map[string]bool{}
	for _, d := range m.Dimensions {
		if !wordRe.MatchString(d) || seen[d] {
			return fmt.Errorf("dimension %q is malformed or repeated", d)
		}
		seen[d] = true
	}
	return nil
}
