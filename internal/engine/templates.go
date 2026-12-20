package engine

import (
	"cmp"
	"context"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"pk95proxapps/internal/doc"
	"pk95proxapps/internal/proxmox"
)

// Templates are the container templates of a package for one storage.
type Templates struct {
	Local        []LocalTemplate        `json:"local"`
	Downloadable []DownloadableTemplate `json:"downloadable"`
}

type LocalTemplate struct {
	VolID string   `json:"volid"`
	Name  string   `json:"name"`
	Size  *float64 `json:"size"`
}

type DownloadableTemplate struct {
	Name    string  `json:"name"`
	Version *string `json:"version"`
}

// has says whether the form may choose it: "", the id of a local one or "download:<name>".
func (t Templates) has(choice string) bool {
	if choice == "" {
		return true
	}
	name, download := strings.CutPrefix(choice, "download:")
	return slices.ContainsFunc(t.Local, func(x LocalTemplate) bool { return x.VolID == choice }) ||
		download && slices.ContainsFunc(t.Downloadable, func(x DownloadableTemplate) bool { return x.Name == name })
}

// appliances are the templates of a package a node can download; none when the index is not readable.
func appliances(ctx context.Context, c *proxmox.Client, node, pkg string) []DownloadableTemplate {
	list, _ := c.Appliances(ctx, node)
	out := []DownloadableTemplate{}
	for _, t := range list {
		if t.Str("package") != pkg || t.Str("section") != "system" || cmp.Or(t.Str("architecture"), "amd64") != "amd64" {
			continue
		}
		item := DownloadableTemplate{Name: t.Str("template")}
		if t["version"] != nil {
			v := doc.Text(t["version"])
			item.Version = &v
		}
		out = append(out, item)
	}
	newestFirst(out, func(t DownloadableTemplate) string { return t.Name })
	return out
}

// templates are those on a storage and, of the downloadable ones, those it does not have yet.
func templates(ctx context.Context, c *proxmox.Client, node, storage, pkg string, downloadable []DownloadableTemplate) Templates {
	out := Templates{Local: []LocalTemplate{}, Downloadable: []DownloadableTemplate{}}
	files, _ := c.TemplateFiles(ctx, node, storage) // a storage that is not readable has none
	for _, f := range files {
		_, name, found := strings.Cut(f.VolID, "/")
		if !found {
			name = f.VolID
		}
		if strings.HasPrefix(name, pkg+"_") && strings.Contains(name, "_amd64") {
			out.Local = append(out.Local, LocalTemplate{f.VolID, name, f.Size})
		}
	}
	newestFirst(out.Local, func(t LocalTemplate) string { return t.Name })
	for _, t := range downloadable {
		if !slices.ContainsFunc(out.Local, func(l LocalTemplate) bool { return l.Name == t.Name }) {
			out.Downloadable = append(out.Downloadable, t)
		}
	}
	return out
}

var (
	templateVersion = regexp.MustCompile(`_(\d[^_]*)_`)
	digits          = regexp.MustCompile(`\d+`)
)

// version reads "debian-13-standard_13.1-2_amd64.tar.zst" as 13, 1, 2.
func version(name string) []int {
	m := templateVersion.FindStringSubmatch(name)
	if m == nil {
		return nil
	}
	var out []int
	for _, d := range digits.FindAllString(m[1], -1) {
		n, _ := strconv.Atoi(d)
		out = append(out, n)
	}
	return out
}

func newestFirst[T any](list []T, name func(T) string) {
	slices.SortStableFunc(list, func(a, b T) int { return slices.Compare(version(name(b)), version(name(a))) })
}
