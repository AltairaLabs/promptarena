package compiler

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/AltairaLabs/PromptKit/runtime/v2/prompt"
	"github.com/AltairaLabs/PromptKit/runtime/v2/skills"

	"github.com/AltairaLabs/promptarena/v2/arena/arenaconfig"
)

const skillMDFilename = "SKILL.md"

// errPathTraversal is returned when a YAML-sourced path escapes the pack directory.
var errPathTraversal = fmt.Errorf("path traversal detected")

// validatePathContainment checks that resolvedAbs is within or equal to baseDir.
//
// Both rawPath and baseDir are resolved to absolute paths before comparison
// so a relative baseDir (e.g. "examples/foo") doesn't false-positive against
// an already-absolute rawPath stored by the config loader.
func validatePathContainment(rawPath, baseDir string) error {
	absBase, err := filepath.Abs(baseDir)
	if err != nil {
		return fmt.Errorf("resolve base dir %q: %w", baseDir, err)
	}
	absBase = filepath.Clean(absBase)

	absPath := rawPath
	if !filepath.IsAbs(absPath) {
		absPath = filepath.Join(absBase, absPath)
	}
	absPath = filepath.Clean(absPath)

	if absPath != absBase && !strings.HasPrefix(absPath, absBase+string(filepath.Separator)) {
		return fmt.Errorf("%w: %q resolves outside pack directory %q", errPathTraversal, rawPath, baseDir)
	}
	return nil
}

// ValidateSkills returns the problems with the pack's skills' allowed-tools:
// a tool that is not in the pack and so can never be granted.
//
// Deprecated: these are errors now; use ValidateSkillErrors, which reports
// them along with every other skill configuration error.
func ValidateSkills(pack *prompt.Pack, packDir string) []string {
	return validateSkillAllowedTools(pack, packDir)
}

// ValidateSkillErrors returns blocking errors for skill configuration in the pack.
func ValidateSkillErrors(pack *prompt.Pack, packDir string) []string {
	var errs []string

	// seen maps skill name -> canonical location ("" for inline, else abs skill dir).
	// Duplicates are allowed when they resolve to the same location; this mirrors
	// the runtime registry, which uses such "duplicates" to upgrade the preload flag.
	seen := make(map[string]string)

	for i := range pack.Skills {
		src := pack.Skills[i]
		if src == nil {
			continue
		}
		dir := prompt.SkillPath(src)
		if dir != "" {
			errs = append(errs, validateSkillDirectory(dir, packDir, i, seen)...)
		} else if src.Name != "" {
			errs = append(errs, validateInlineSkill(src, i, seen)...)
		}
	}

	if pack.Workflow != nil {
		errs = append(errs, validateWorkflowStateSkills(pack.Workflow, packDir)...)
	}

	errs = append(errs, validateSkillAllowedTools(pack, packDir)...)

	return errs
}

// validateSkillAllowedTools returns an error for each skill allowed-tools entry
// the skill could never be granted: a pattern, or a non-MCP name the pack
// doesn't define. The runtime drops such a grant without a word.
// `promptarena validate` applies the same rule (arenaconfig.SkillAllowedToolIssues).
func validateSkillAllowedTools(pack *prompt.Pack, packDir string) []string {
	defined := make(map[string]bool, len(pack.Tools))
	for name := range pack.Tools {
		defined[name] = true
	}

	var errs []string
	for i := range pack.Skills {
		dir := prompt.SkillPath(pack.Skills[i])
		if dir == "" {
			continue
		}
		absDir, err := ResolveSkillDir(dir, packDir)
		if err != nil {
			continue // reported by validateSkillDirectory
		}
		errs = append(errs, checkAllowedToolsCrossRef(absDir, defined)...)
	}
	return errs
}

// ResolveSkillDir returns the directory a skill path names. An @org/name
// reference resolves to where `promptarena skill install` put the skill, which
// is outside the pack directory by design; any other path must stay inside it.
func ResolveSkillDir(dir, packDir string) (string, error) {
	if arenaconfig.IsSkillRef(dir) {
		return arenaconfig.ResolveSkillRef(dir, packDir)
	}
	if err := validatePathContainment(dir, packDir); err != nil {
		return "", err
	}
	if filepath.IsAbs(dir) {
		return dir, nil
	}
	return filepath.Join(packDir, dir), nil
}

// validateSkillDirectory validates a directory-based skill source.
func validateSkillDirectory(dir, packDir string, idx int, seen map[string]string) []string {
	var errs []string

	absDir, err := ResolveSkillDir(dir, packDir)
	if err != nil {
		errs = append(errs, fmt.Sprintf("skills[%d]: %v", idx, err))
		return errs
	}

	info, err := os.Stat(absDir)
	if err != nil || !info.IsDir() {
		errs = append(errs, fmt.Sprintf("skills[%d]: directory %q does not exist", idx, dir))
		return errs
	}

	err = filepath.WalkDir(absDir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() || d.Name() != skillMDFilename {
			return nil
		}

		meta, parseErr := skills.ParseSkillMetadata(path)
		if parseErr != nil {
			errs = append(errs, fmt.Sprintf("skills[%d]: failed to parse %s: %v", idx, path, parseErr))
			return nil
		}

		skillDir := filepath.Dir(path)
		if prev, exists := seen[meta.Name]; exists && prev != skillDir {
			errs = append(errs, fmt.Sprintf("skills[%d]: duplicate skill name %q", idx, meta.Name))
		}
		seen[meta.Name] = skillDir

		return nil
	})
	if err != nil {
		errs = append(errs, fmt.Sprintf("skills[%d]: error walking directory %q: %v", idx, dir, err))
	}

	return errs
}

// validateInlineSkill validates an inline skill definition.
func validateInlineSkill(src *prompt.SkillSourceConfig, idx int, seen map[string]string) []string {
	var errs []string

	if src.Name == "" {
		errs = append(errs, fmt.Sprintf("skills[%d]: inline skill missing required field: name", idx))
	}
	if src.Description == "" {
		errs = append(errs, fmt.Sprintf("skills[%d]: inline skill %q missing required field: description", idx, src.Name))
	}
	if src.Instructions == "" {
		errs = append(errs, fmt.Sprintf("skills[%d]: inline skill %q missing required field: instructions", idx, src.Name))
	}

	if src.Name != "" {
		if _, exists := seen[src.Name]; exists {
			errs = append(errs, fmt.Sprintf("skills[%d]: duplicate skill name %q", idx, src.Name))
		}
		seen[src.Name] = ""
	}

	return errs
}

// validateWorkflowStateSkills validates skill paths referenced by workflow states.
func validateWorkflowStateSkills(wf *prompt.WorkflowConfig, packDir string) []string {
	var errs []string

	for name, state := range wf.States {
		if state.Skills == "" || strings.EqualFold(state.Skills, "none") {
			continue
		}

		// Skip glob patterns — they're runtime filters, not directory paths.
		if strings.ContainsAny(state.Skills, "*?[") {
			continue
		}

		if err := validatePathContainment(state.Skills, packDir); err != nil {
			errs = append(errs, fmt.Sprintf("workflow state %q: %v", name, err))
			continue
		}

		absPath := state.Skills
		if !filepath.IsAbs(absPath) {
			absPath = filepath.Join(packDir, absPath)
		}

		info, err := os.Stat(absPath)
		if err != nil || !info.IsDir() {
			errs = append(errs, fmt.Sprintf(
				"workflow state %q: skills path %q does not exist", name, state.Skills))
		}
	}

	return errs
}

// checkAllowedToolsCrossRef checks the allowed-tools of every SKILL.md under
// absDir against the pack's tools.
func checkAllowedToolsCrossRef(absDir string, packToolNames map[string]bool) []string {
	var issues []string

	_ = filepath.WalkDir(absDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || d.Name() != skillMDFilename {
			return nil //nolint:nilerr // skip non-SKILL.md files
		}

		meta, parseErr := skills.ParseSkillMetadata(path)
		if parseErr != nil || meta == nil {
			return nil
		}

		issues = append(issues, arenaconfig.SkillAllowedToolIssues(meta.Name, meta.AllowedTools, packToolNames, false)...)
		return nil
	})

	return issues
}
