package skills

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sunbook/internal/config"
)

func writeTestSkill(t *testing.T, baseDir, folder, content string) {
	t.Helper()
	dir := filepath.Join(baseDir, folder)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestDiscoverPrecedenceFrontmatterAndDisabled(t *testing.T) {
	ws := t.TempDir()
	cfgDir := t.TempDir()
	homeDir := t.TempDir()
	extraDir := t.TempDir()

	writeTestSkill(t, filepath.Join(ws, ".sunbook", "skills"), "go-review", `---
name: go-review
description: Workspace SunBook Go review workflow
triggers: ["*.go", "go.mod"]
tags:
  - go
  - review
allowed-tools: [read_file, code_intel]
---

# Go Review
Always run go test -race.
`)
	// Shadowed by .sunbook/skills/go-review
	writeTestSkill(t, filepath.Join(ws, ".claude", "skills"), "go-review", `---
name: go-review
description: Lower priority claude skill
---
Old instructions.
`)
	// Unique compat workspace skill
	writeTestSkill(t, filepath.Join(ws, ".agents", "skills"), "sql-audit", `---
name: sql-audit
description: >
  Audit SQL queries for
  injection and missing indexes
---
Check prepared statements.
`)
	// User native skill
	writeTestSkill(t, filepath.Join(cfgDir, "skills"), "release-notes", `---
name: release-notes
description: Generate changelog entries
user-invocable: true
disable-model-invocation: true
---
Format release notes cleanly.
`)
	// User compat skill
	writeTestSkill(t, filepath.Join(homeDir, ".claude", "skills"), "legacy-tool", `---
name: legacy-tool
description: Disabled skill
---
Legacy body.
`)
	// Extra dir skill
	writeTestSkill(t, extraDir, "extra-lint", `# Extra Lint
Run custom linter across repository.
`)

	cat := Discover(context.Background(), DiscoverOptions{
		WorkspaceRoot: ws,
		ConfigDir:     cfgDir,
		HomeDir:       homeDir,
		Config: config.NativeSkillsConfig{
			Disabled:  []string{"legacy-tool"},
			ExtraDirs: []string{extraDir},
		},
	})

	all := cat.All()
	if len(all) != 5 {
		t.Fatalf("expected 5 non-shadowed skills, got %d: %+v", len(all), all)
	}

	goRev, ok := cat.Find("go-review")
	if !ok {
		t.Fatal("expected go-review skill")
	}
	if goRev.Scope != ScopeWorkspace || !strings.Contains(goRev.Description, "Workspace SunBook") {
		t.Fatalf("expected workspace precedence for go-review, got %+v", goRev)
	}
	if len(goRev.Triggers) != 2 || len(goRev.Tags) != 2 || len(goRev.AllowedTools) != 2 {
		t.Fatalf("frontmatter arrays not parsed: %+v", goRev)
	}

	sqlAud, ok := cat.Find("sql-audit")
	if !ok || sqlAud.Scope != ScopeCompatWorkspace || !strings.Contains(sqlAud.Description, "injection") {
		t.Fatalf("compat workspace skill failed: %+v (ok=%v)", sqlAud, ok)
	}

	// Disabled skill should not be returned by Find, but visible via FindAny.
	if _, ok := cat.Find("legacy-tool"); ok {
		t.Fatal("disabled skill should not match Find")
	}
	if legacy, ok := cat.FindAny("legacy-tool"); !ok || !legacy.Disabled {
		t.Fatalf("expected disabled skill in FindAny, got %+v (ok=%v)", legacy, ok)
	}

	// ModelVisible excludes disable-model-invocation and disabled skills.
	promptCat := cat.FormatPromptCatalog()
	if !strings.Contains(promptCat, "go-review") || !strings.Contains(promptCat, "sql-audit") || !strings.Contains(promptCat, "extra-lint") {
		t.Fatalf("prompt catalog missing expected skills:\n%s", promptCat)
	}
	if strings.Contains(promptCat, "release-notes") || strings.Contains(promptCat, "legacy-tool") {
		t.Fatalf("prompt catalog should exclude disable-model-invocation & disabled skills:\n%s", promptCat)
	}

	// LoadBody reads body + bundled scripts.
	scriptDir := filepath.Join(goRev.DirPath, "scripts")
	if err := os.MkdirAll(scriptDir, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(scriptDir, "check.sh"), []byte("#!/bin/sh\necho ok\n"), 0o755)
	loaded, err := LoadBody(context.Background(), nil, goRev)
	if err != nil {
		t.Fatalf("LoadBody: %v", err)
	}
	if !strings.Contains(loaded.Body, "go test -race") || len(loaded.BundledFiles) != 1 || loaded.BundledFiles[0] != "scripts/check.sh" {
		t.Fatalf("unexpected loaded skill: %+v", loaded)
	}
	formatted := FormatLoadedSkill(loaded)
	if !strings.Contains(formatted, `<active_skill name="go-review"`) || !strings.Contains(formatted, "scripts/check.sh") {
		t.Fatalf("unexpected FormatLoadedSkill:\n%s", formatted)
	}
}

func TestDisableCompatDirsAndCreateTemplate(t *testing.T) {
	ws := t.TempDir()
	homeDir := t.TempDir()
	writeTestSkill(t, filepath.Join(ws, ".claude", "skills"), "compat-only", "---\nname: compat-only\ndescription: hidden\n---\nBody")

	cat := Discover(context.Background(), DiscoverOptions{
		WorkspaceRoot: ws,
		HomeDir:       homeDir,
		Config:        config.NativeSkillsConfig{DisableCompatDirs: true},
	})
	if len(cat.All()) != 0 {
		t.Fatalf("expected 0 skills when DisableCompatDirs=true, got %+v", cat.All())
	}

	targetDir := filepath.Join(ws, ".sunbook", "skills")
	created, err := CreateTemplate(targetDir, "My New Skill", "Run integration checks", ScopeWorkspace, ".sunbook/skills")
	if err != nil {
		t.Fatalf("CreateTemplate: %v", err)
	}
	if created.ID != "my-new-skill" {
		t.Fatalf("expected normalized slug my-new-skill, got %q", created.ID)
	}
	// Duplicate creation fails cleanly.
	if _, err := CreateTemplate(targetDir, "My New Skill", "dup", ScopeWorkspace, ".sunbook/skills"); err == nil {
		t.Fatal("expected error creating duplicate skill")
	}
	cat2 := Discover(context.Background(), DiscoverOptions{
		WorkspaceRoot: ws,
		HomeDir:       homeDir,
		Config:        config.NativeSkillsConfig{DisableCompatDirs: true},
	})
	if sk, ok := cat2.Find("my-new-skill"); !ok || sk.Description != "Run integration checks" {
		t.Fatalf("rediscovered created skill failed: %+v (ok=%v)", sk, ok)
	}
}
