package komari

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestKomariPluginManifestContract validates komari-plugin/ against Komari v1.6.2's
// real manifest.go & http.ServeFile constraints so invalid manifests or 301-redirect
// traps (like naming an iframe file index.html) are caught before deployment.
func TestKomariPluginManifestContract(t *testing.T) {
	pluginDir := filepath.Join("..", "..", "komari-plugin")
	raw, err := os.ReadFile(filepath.Join(pluginDir, "komari-plugin.json"))
	if err != nil {
		t.Fatalf("read komari-plugin.json: %v", err)
	}

	var manifest struct {
		Name        any    `json:"name"`
		Short       string `json:"short"`
		Version     string `json:"version"`
		Entry       string `json:"entry"`
		Permissions struct {
			AllowRoutes bool `json:"allowRoutes"`
			Node        bool `json:"node"`
		} `json:"permissions"`
		Pages []struct {
			Title      any    `json:"title"`
			Type       string `json:"type"`
			File       string `json:"file"`
			URL        string `json:"url"`
			Visibility string `json:"visibility"`
		} `json:"pages"`
		Configuration struct {
			Type string `json:"type"`
			Data []struct {
				Key  string `json:"key"`
				Type string `json:"type"`
			} `json:"data"`
		} `json:"configuration"`
	}
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatalf("parse komari-plugin.json: %v", err)
	}

	if manifest.Short == "" {
		t.Fatal("manifest.short is required")
	}
	if manifest.Name == nil {
		t.Fatal("manifest.name is required")
	}
	if manifest.Entry == "" {
		t.Fatal("manifest.entry is required")
	}
	if _, err := os.Stat(filepath.Join(pluginDir, manifest.Entry)); err != nil {
		t.Fatalf("manifest entry %q missing: %v", manifest.Entry, err)
	}
	if !manifest.Permissions.AllowRoutes || !manifest.Permissions.Node {
		t.Fatal("manifest must declare permissions.allowRoutes=true and permissions.node=true")
	}
	if len(manifest.Pages) == 0 {
		t.Fatal("manifest must declare at least one admin page")
	}
	for i, page := range manifest.Pages {
		if page.Title == nil {
			t.Fatalf("pages[%d].title is required by Komari validateManifest", i)
		}
		if page.Type == "redirect" {
			if !strings.HasPrefix(page.URL, "/api/plugin/cdt-pilot/") {
				t.Fatalf("pages[%d].url %q must start with /api/plugin/cdt-pilot/", i, page.URL)
			}
		}
		if page.Type == "iframe" {
			if page.File == "" {
				t.Fatalf("pages[%d].file is required for iframe", i)
			}
			// Guard against Go http.ServeFile 301-redirecting .../index.html -> ./ (404 in Komari)
			if strings.EqualFold(filepath.Base(page.File), "index.html") {
				t.Fatalf("pages[%d].file must NOT be named index.html (triggers Go http.ServeFile 301 -> 404 in Komari)", i)
			}
			content, err := os.ReadFile(filepath.Join(pluginDir, page.File))
			if err != nil {
				t.Fatalf("pages[%d].file %q missing: %v", i, page.File, err)
			}
			if !strings.Contains(string(content), "/api/plugin/cdt-pilot/") {
				t.Fatalf("pages[%d].file %q must embed /api/plugin/cdt-pilot/", i, page.File)
			}
		}
	}
	if manifest.Configuration.Type != "managed" || len(manifest.Configuration.Data) == 0 {
		t.Fatal("manifest.configuration.data must be a non-empty array (Komari uses 'data', not 'items')")
	}
}
