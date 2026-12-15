package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type object = map[string]any

type callError struct {
	message   string
	temporary bool
}

func (e *callError) Error() string { return e.message }

// call sends one command to the local listener. Mutating requests are never retried.
func call(ctx context.Context, client *http.Client, path string, payload object) (object, error) {
	method := http.MethodGet
	var body io.Reader
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			return nil, errors.New("无法编码命令参数")
		}
		method, body = http.MethodPost, bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://local-ci/cli/"+path, body)
	if err != nil {
		return nil, errors.New("本机命令路径无效")
	}
	req.Header.Set("Accept", "application/json")
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, &callError{message: "无法联系本机程序，或请求未在时限内完成", temporary: true}
	}
	defer resp.Body.Close()
	const maxReply = 8 << 20
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxReply+1))
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, &callError{message: "读取本机程序响应时连接中断", temporary: true}
	}
	if len(raw) > maxReply {
		return nil, errors.New("本机程序响应超过大小限制")
	}

	var result object
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber() // GitHub identifiers must round-trip exactly in --json output.
	valid := decoder.Decode(&result) == nil && result != nil && decoder.Decode(&struct{}{}) == io.EOF
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := fmt.Sprintf("本机程序返回 HTTP %d", resp.StatusCode)
		if detail, ok := result["error"].(string); valid && ok && detail != "" {
			for _, key := range []string{"token", "code", "pem"} {
				if secret, ok := payload[key].(string); ok && secret != "" {
					detail = strings.ReplaceAll(detail, secret, "[已隐藏]")
					if key == "pem" && strings.TrimSpace(secret) != "" {
						detail = strings.ReplaceAll(detail, strings.TrimSpace(secret), "[已隐藏]")
					}
				}
			}
			msg += "：" + detail
		}
		code := resp.StatusCode
		return nil, &callError{message: msg, temporary: code == 408 || code == 429 || code == 500 || code == 502 || code == 503 || code == 504}
	}
	if !valid {
		return nil, errors.New("本机程序返回了无效的 JSON 对象")
	}
	return result, nil
}

// waitSmoke follows the original check, including its device cleanup stage.
// On every error it returns the last response positively matched to that check.
func waitSmoke(ctx context.Context, client *http.Client, first object, interval time.Duration) (object, error) {
	id, _ := first["check_id"].(string)
	if id == "" {
		if first["status"] == "no_test" {
			return first, errors.New("当前没有验收测试")
		}
		return first, errors.New("验收响应缺少 check_id")
	}
	if interval <= 0 {
		return first, errors.New("验收轮询间隔必须为正数")
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	path := "smoke?check_id=" + url.QueryEscape(id)
	latest := first
	var lastErr error
	for {
		switch latest["status"] {
		case "passed":
			return latest, nil
		case "failed", "incomplete":
			summary, _ := latest["summary"].(string)
			if summary == "" {
				summary = "验收未通过或设备记录不完整"
			}
			return latest, errors.New(summary)
		case "running", "pending_cleanup":
		default:
			return latest, errors.New("本机程序返回了未知的验收状态")
		}

		select {
		case <-ctx.Done():
			return latest, errors.Join(ctx.Err(), lastErr)
		case <-ticker.C:
		}
		next, err := call(ctx, client, path, nil)
		if err != nil {
			var ce *callError
			if errors.As(err, &ce) && ce.temporary {
				lastErr = err
				continue
			}
			return latest, err
		}
		if next["check_id"] != id {
			return latest, errors.New("验收编号已变更，结束对原测试的跟踪")
		}
		latest, lastErr = next, nil
	}
}
