package apps

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/rx1223/sparemill/internal/deviceapi"
)

func (c *control) checkInviteRoute(ctx context.Context, address string, local bool) error {
	if len(strings.Fields(address)) != 1 || strings.ContainsAny(address, "?#") {
		return errors.New("请只填写设备 API 的地址")
	}
	if isLocalInviteAddress(address) && (!local || address != "http://"+deviceAddr) {
		return errors.New("回环地址只能用于同机试跑。邀请其他设备时，请填写公司网络的 HTTPS 地址")
	}
	c.mu.RLock()
	ready := c.engine != nil && !c.retired
	c.mu.RUnlock()
	if !ready {
		return errors.New("请先保存 GitHub 仓库配置")
	}
	return c.reg.CheckAddress(ctx, address, c.inviteTransport)
}

func (c *control) reissueChecked(ctx context.Context, id string, panel bool) (string, deviceapi.IssuedInvite, error) {
	if address := c.reg.InvitationAddress(id); address != "" {
		if err := c.checkInviteRoute(ctx, address, address == "http://"+deviceAddr); err != nil {
			return "", deviceapi.IssuedInvite{}, err
		}
	}
	if err := ctx.Err(); err != nil {
		return "", deviceapi.IssuedInvite{}, err
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.retired || c.engine == nil {
		return "", deviceapi.IssuedInvite{}, errChanged
	}
	return c.reg.Reissue(id, panel)
}

func (c *control) inviteNetworkAction(ctx context.Context, action, address string, confirmed bool, lang string) (map[string]string, error) {
	address = strings.TrimSpace(address)
	result := map[string]string{"state": "checked", "address": address}
	if action == "setup-serve" {
		var err error
		result, err = c.setupServe(ctx, confirmed)
		if err != nil || result["state"] == "approval" {
			return result, err
		}
		address = result["address"]
	}
	if err := c.checkInviteRoute(ctx, address, false); err != nil {
		// Preserve a newly installed mapping if the first TLS certificate is
		// still being provisioned. Rechecking must not repeat the setup.
		if action == "setup-serve" {
			result["check_error"] = nativeText(lang, err.Error())
			return result, nil
		}
		return nil, err
	}
	result["verified"] = "true"
	return result, nil
}

func (c *control) serveNetworkAction(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.URL.RawQuery != "" || r.ParseForm() != nil {
		writeCLIError(w, 400, errors.New("Invalid request"))
		return
	}
	lang := w.Header().Get("Content-Language")
	action := "check-address"
	if r.URL.Path == "/invite/setup" {
		action = "setup-serve"
	}
	result, err := c.inviteNetworkAction(r.Context(), action, r.PostForm.Get("address"), r.PostForm.Get("confirmed") == "true", lang)
	if err != nil {
		writeCLIError(w, 400, errors.New(nativeText(lang, err.Error())))
		return
	}
	writeCLIJSON(w, 200, result)
}
