// Package guides embeds the role-specific agent instructions in each release.
package guides

import (
	"bytes"
	"embed"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

//go:embed sparemill-admin/*.md sparemill-runner/*.md prompts*.md
var files embed.FS

func name(role string) string {
	if role == "coordinator" {
		return "sparemill-admin"
	}
	return "sparemill-runner"
}
func filename(base string, english bool) string {
	if english {
		return base + ".en.md"
	}
	return base + ".md"
}
func Show(role string, english bool) ([]byte, error) {
	return files.ReadFile(name(role) + "/" + filename("SKILL", english))
}
func Prompts(english bool) ([]byte, error) { return files.ReadFile(filename("prompts", english)) }

func Install(role, base string, english bool) (string, error) {
	if base == "" {
		return "", errors.New("请用 --dir 指定 skills 父目录")
	}
	dir := filepath.Join(base, name(role))
	contents, err := Show(role, english)
	if err != nil {
		return "", err
	}
	if err = os.MkdirAll(dir, 0755); err != nil {
		return "", err
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() {
		return "", errors.New("skill 目标必须是目录")
	}
	target := filepath.Join(dir, "SKILL.md")
	temp, err := os.CreateTemp(dir, ".sparemill-skill-*")
	if err != nil {
		return "", err
	}
	defer os.Remove(temp.Name())
	if _, err = temp.Write(contents); err == nil {
		err = temp.Chmod(0644)
	}
	closeErr := temp.Close()
	if err != nil {
		return "", err
	}
	if closeErr != nil {
		return "", closeErr
	}
	// An agent can repeat installation without erasing local changes.
	if err = os.Link(temp.Name(), target); errors.Is(err, os.ErrExist) {
		if info, e := os.Lstat(target); e == nil && info.Mode().IsRegular() {
			if old, e := os.ReadFile(target); e == nil && bytes.Equal(old, contents) {
				return target, nil
			}
		}
		return "", fmt.Errorf("已存在不同的 skill，请检查后自行合并：%s", target)
	}
	return target, err
}
