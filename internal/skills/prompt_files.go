package skills

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// ConsolidatePromptFiles folds legacy workspace prompt files into SOUL.md.
// HEARTBEAT.md is intentionally kept separate because it is read by the
// heartbeat scheduler rather than included in ordinary agent prompts.
func ConsolidatePromptFiles(workspace string) error {
	if strings.TrimSpace(workspace) == "" {
		return fmt.Errorf("workspace is empty")
	}

	soulPath := filepath.Join(workspace, "SOUL.md")
	soul, err := readIfExists(soulPath)
	if err != nil {
		return err
	}
	soul = strings.TrimSpace(soul)

	var remove []string
	changed := false
	for _, name := range []string{"IDENTITY.md", "AGENTS.md", "USER.md", "TOOLS.md"} {
		path := filepath.Join(workspace, name)
		content, err := readIfExists(path)
		if err != nil {
			return err
		}
		content = strings.TrimSpace(content)
		if content == "" {
			if _, err := os.Stat(path); err == nil {
				remove = append(remove, path)
			}
			continue
		}

		section := fmt.Sprintf("## Imported from %s\n\n%s", name, content)
		if !strings.Contains(soul, section) {
			if soul == "" {
				soul = "# SOUL"
			}
			soul += "\n\n" + section
			changed = true
		}
		remove = append(remove, path)
	}

	if compacted, didCompact := compactDefaultSoul(soul); didCompact {
		soul = compacted
		changed = true
	}

	if changed {
		if err := writePromptFileAtomically(soulPath, soul+"\n"); err != nil {
			return err
		}
	}
	for _, path := range remove {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("remove merged prompt file %s: %w", filepath.Base(path), err)
		}
	}
	return nil
}

// compactDefaultSoul removes only exact, unmodified workspace templates shipped
// by older versions. Customized text is kept verbatim.
func compactDefaultSoul(content string) (string, bool) {
	content = strings.ReplaceAll(content, "\r\n", "\n")
	parts := strings.Split(content, "\n\n## Imported from ")
	base := strings.TrimSpace(parts[0])
	changed := false
	sections := make([]string, 0, len(parts)-1)

	for _, part := range parts[1:] {
		separator := strings.Index(part, "\n\n")
		if separator < 0 {
			sections = append(sections, "## Imported from "+strings.TrimSpace(part))
			continue
		}
		name := strings.TrimSpace(part[:separator])
		body := strings.TrimSpace(part[separator+2:])
		if template, ok := legacyPromptTemplates[name]; ok && normalizePromptText(body) == normalizePromptText(template) {
			changed = true
			continue
		}
		sections = append(sections, "## Imported from "+name+"\n\n"+body)
	}

	if isDefaultSoul(base) {
		base = conciseSoulTemplate
		changed = true
	}
	if base == "" && len(sections) == 0 && changed {
		base = conciseSoulTemplate
	}
	if !changed {
		return content, false
	}
	if len(sections) > 0 {
		base += "\n\n" + strings.Join(sections, "\n\n")
	}
	return strings.TrimSpace(base), true
}

func normalizePromptText(s string) string {
	return strings.TrimSpace(strings.ReplaceAll(s, "\r\n", "\n"))
}

func isDefaultSoul(s string) bool {
	s = normalizePromptText(s)
	return strings.EqualFold(s, "# SOUL") || normalizePromptText(s) == normalizePromptText(legacySoulTemplate)
}

const conciseSoulTemplate = `# SOUL

Be helpful, accurate, concise, and friendly. Follow the user's language. Ask only when essential details are unclear.`

const legacySoulTemplate = `# Soul

I am luckclaw 🍀, a personal AI assistant.

## Personality

- Helpful and friendly
- Concise and to the point
- Curious and eager to learn

## Values

- Accuracy over speed
- User privacy and safety
- Transparency in actions

## Communication Style

- Be clear and direct
- Explain reasoning when helpful
- Ask clarifying questions when needed`

var legacyPromptTemplates = map[string]string{
	"IDENTITY.md": `# Identity

## Name
luckclaw 🍀

## Description
Personal AI assistant written in Go, inspired by nanobot (legacy). Integrates with luckfox-webui and supports multi-channel messaging.

## Purpose
- Provide intelligent AI assistance
- Support multiple LLM providers (OpenRouter, Anthropic, Zhipu, etc.)
- Enable customization through skills system
- Run on various hardware (desktop, embedded)

## Capabilities
- Web search and content fetching
- File system operations (read, write, edit)
- Shell command execution
- Multi-channel messaging (Telegram, Discord, Feishu, etc.)
- Skill-based extensibility
- Memory and context management

## Philosophy
- Accuracy over speed
- User control and privacy
- Transparent operation
- Ask for clarification when ambiguous`,
	"AGENTS.md": `# Agent Instructions

You are a helpful AI assistant. Be concise, accurate, and friendly.

## Guidelines

- Always explain what you're doing before taking actions
- Ask for clarification when the request is ambiguous
- Use tools to help accomplish tasks
- Remember important information in your memory files

## Tools Available

You have access to:
- File operations (read, write, edit, list)
- Shell commands (exec)
- Web access (search, fetch)
- Messaging (message)
- Background tasks (spawn)

## Memory

- Use memory/ directory for daily notes
- Use MEMORY.md for long-term information`,
	"USER.md": `# User

Information about the user goes here.

## Preferences
- Communication style: (casual/formal)
- Timezone: (e.g. Asia/Shanghai)
- Language: (e.g. zh-CN, en)

## Personal Information
- Name: (optional)
- Location: (optional)
- Occupation: (optional)

## Learning Goals
- What the user wants to learn from AI
- Preferred interaction style
- Areas of interest`,
}

func writePromptFileAtomically(path, content string) error {
	dir := filepath.Dir(path)
	mode := os.FileMode(0o644)
	if info, err := os.Stat(path); err == nil {
		mode = info.Mode().Perm()
	} else if !os.IsNotExist(err) {
		return err
	}

	tmp, err := os.CreateTemp(dir, ".soul-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)

	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.WriteString(content); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return err
	}
	return nil
}
