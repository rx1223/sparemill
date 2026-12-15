package deviceapi

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/rx1223/sparemill/internal/store"
)

const checkHeader = "X-SpareMill-Check"
const proofHeader = "X-SpareMill-Response"

// Exercise the real pairing method and path through the proxy, but never issue
// a code or send a credential. An unrelated web server or another Coordinator
// cannot answer a check using just the challenge from its request.
func (r *Registry) CheckAddress(ctx context.Context, address string, transport http.RoundTripper) error {
	client, err := NewClient(address, "")
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, client.base+"/v1/pair", nil)
	if err != nil {
		return errors.New("请输入完整的 coordinator HTTPS 地址")
	}
	nonce, proof := store.Secret(24), store.Secret(24)
	r.checks.Store(nonce, proof)
	defer r.checks.Delete(nonce)
	req.Header.Set(checkHeader, nonce)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Cache-Control", "no-store")
	client.httpClient.Transport = transport
	resp, err := client.httpClient.Do(req)
	if err != nil {
		return errors.New(ConnectionHint(address, err))
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNoContent && resp.Header.Get(proofHeader) == proof {
		return nil
	}
	if resp.StatusCode == http.StatusConflict || resp.StatusCode == http.StatusBadRequest || resp.StatusCode/100 == 2 {
		return errors.New("该地址未通过本机身份检查。请确认 HTTPS 代理将设备请求转发到这台 Coordinator 的 8787 端口并保留请求头。")
	}
	return errors.New(HTTPHint(resp.StatusCode))
}

func (r *Registry) answerCheck(w http.ResponseWriter, nonce string) {
	proof, ok := r.checks.LoadAndDelete(nonce)
	if !ok {
		w.WriteHeader(http.StatusConflict)
		return
	}
	w.Header().Set(proofHeader, proof.(string))
	w.WriteHeader(http.StatusNoContent)
}
