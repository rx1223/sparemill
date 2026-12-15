package coordinator

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"path"
	"strings"
	"unicode"
)

const MaxWorkflowBytes = 256 << 10

// WorkflowFile is identified by GitHub's workflow ID and repository-relative path.
type WorkflowFile struct {
	ID                int64
	Name, Path, State string
}

func (f WorkflowFile) valid() bool {
	const dir = ".github/workflows/"
	name, ok := strings.CutPrefix(f.Path, dir)
	return f.ID > 0 && ok && !strings.ContainsAny(name, "/\\") && strings.IndexFunc(name, unicode.IsControl) < 0 && (path.Ext(name) == ".yml" || path.Ext(name) == ".yaml")
}

type WorkflowCatalog struct {
	Repository, Branch string
	Files              []WorkflowFile
	More               bool
}

func (c *Coordinator) WorkflowCatalog(ctx context.Context, page int) (WorkflowCatalog, error) {
	v := WorkflowCatalog{Repository: c.settings.Repository}
	branch, err := c.privateBranch(ctx, true)
	if err != nil {
		return v, err
	}
	v.Branch = branch
	if page < 1 || page > 10000 {
		return v, errors.New("工作流页码无效")
	}
	const per = 50
	var result struct {
		Workflows []WorkflowFile
		Total     int `json:"total_count"`
	}
	err = c.api.request(ctx, "GET", fmt.Sprintf("/actions/workflows?per_page=%d&page=%d", per, page), nil, &result)
	if err != nil {
		return v, err
	}
	for _, f := range result.Workflows {
		if f.valid() {
			v.Files = append(v.Files, f)
		}
	}
	v.More = result.Total > page*per
	return v, nil
}

type WorkflowReview struct {
	Repository, Branch, ViewURL, EditURL string
	File                                 WorkflowFile
	Jobs                                 []WorkflowJobPreview
	Notice                               string
}

// Pasted YAML is analyzed on this host. Neither this method nor the web editor
// link sends a proposed workflow or a commit to GitHub.
func (c *Coordinator) WorkflowReview(ctx context.Context, id int64, pasted string) (WorkflowReview, error) {
	v := WorkflowReview{Repository: c.settings.Repository}
	if id <= 0 {
		return v, errors.New("请选择有效的工作流")
	}
	branch, err := c.privateBranch(ctx, true)
	if err != nil {
		return v, err
	}
	v.Branch = branch
	if err = c.api.request(ctx, "GET", fmt.Sprintf("/actions/workflows/%d", id), nil, &v.File); err != nil {
		return v, err
	}
	if v.File.ID != id || !v.File.valid() {
		return v, errors.New("GitHub 返回了无法识别的工作流路径")
	}
	base := "https://github.com/" + v.Repository
	file := ".github/workflows/" + url.PathEscape(path.Base(v.File.Path))
	refpath := "/" + url.PathEscape(branch) + "/" + file
	v.ViewURL = base + "/blob" + refpath
	v.EditURL = base + "/edit" + refpath
	source := []byte(pasted)
	if pasted == "" {
		var content struct {
			Type, Path, Encoding, Content string
			Size                          int
		}
		err = c.api.request(ctx, "GET", "/contents/"+file+"?ref="+url.QueryEscape(branch), nil, &content)
		if errors.Is(err, apiStatus(403)) || errors.Is(err, apiStatus(404)) {
			return v, errors.New("无法读取默认分支上的文件。请检查路径与令牌的 Contents 读取权限，也可以粘贴工作流在本机分析")
		}
		if err != nil {
			return v, err
		}
		if content.Path != v.File.Path || content.Type != "file" || content.Encoding != "base64" || content.Size > MaxWorkflowBytes || len(content.Content) > MaxWorkflowBytes*2 {
			return v, errors.New("请选择 256 KiB 以内的工作流文件")
		}
		source, err = base64.StdEncoding.DecodeString(content.Content)
		if err != nil {
			return v, errors.New("工作流文件编码无效")
		}
	}
	v.Jobs, v.Notice, err = previewWithOptions(source, branch, c.settings)
	return v, err
}
