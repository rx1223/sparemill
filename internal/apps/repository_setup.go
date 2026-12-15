package apps

import (
	_ "embed"
	"regexp"
	"strings"
)

// Share the input grammar with the browser so links can be updated as the
// administrator types, without sending partial input to any server.
const repositoryInputPattern = "^(https://github[.]com/|github[.]com/|git@github[.]com:)?([a-zA-Z0-9][a-zA-Z0-9-]*)/([a-zA-Z0-9_.-]+)/?$"

var repositoryInput = regexp.MustCompile("(?i)" + repositoryInputPattern)

//go:embed coordinator-repository.js
var repositorySetupJS string

func repositorySlug(input string) string {
	parts := repositoryInput.FindStringSubmatch(strings.TrimSpace(input))
	if parts == nil {
		return ""
	}
	name := parts[3]
	if parts[1] != "" {
		name = strings.TrimSuffix(name, ".git")
	}
	if name == "" || name == "." || name == ".." {
		return ""
	}
	return parts[2] + "/" + name
}
