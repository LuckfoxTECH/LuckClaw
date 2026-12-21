package skills

import (
	"embed"
	"errors"
	"os"
	"path/filepath"
)

//go:embed builtin/device-oled/SKILL.md
var builtinSkills embed.FS

// EnsureDeviceOLEDSkill installs the packaged OLED instructions without
// overwriting a workspace copy that the user has customized.
func EnsureDeviceOLEDSkill(workspace string) error {
	path := filepath.Join(workspace, "skills", "device-oled", "SKILL.md")
	if _, err := os.Stat(path); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	content, err := builtinSkills.ReadFile("builtin/device-oled/SKILL.md")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return nil
		}
		return err
	}
	if _, err := file.Write(content); err != nil {
		_ = file.Close()
		return err
	}
	return file.Close()
}
