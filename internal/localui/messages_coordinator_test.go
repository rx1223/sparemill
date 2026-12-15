package localui

import (
	"strings"
	"testing"
)

func TestCoordinatorMessagesKeepNamesAndLocalizeNestedDiagnostics(t *testing.T) {
	tests := []struct {
		message string
		want    []string
	}{
		{"已连接 公司/仓库 并保存配置。已验证任务列表和 Runner 列表的读取权限。", []string{"Connected to 公司/仓库", "Verified read access"}},
		{"查看 arm64 设备状态", []string{"View arm64 devices"}},
		{"查看 ARM64/x64 设备状态", []string{"View ARM64/x64 devices"}},
		{"仓库 example/build · 自动选择架构", []string{"Repository example/build · Auto Architecture"}},
		{"12-09 15:04:05 ACDT · 设备核验 VM 归属", []string{"12-09 15:04:05 ACDT", "Device verified VM ownership"}},
		{"需要 4 vCPU、8192 MiB，2 台架构匹配的设备余量不足（本机 Mac 可提供 2 vCPU、3072 MiB，设计团队 可提供 3 vCPU、4096 MiB）；1 台设备已暂停共享。", []string{"4 vCPU and 8192 MiB", "本机 Mac offers 2 vCPU and 3072 MiB", "设计团队 offers 3 vCPU and 4096 MiB", "Sharing is paused"}},
		{"无法读取任务列表。确认仓库已启用 GitHub Actions，令牌具有 Actions 读取权限。组织若要求审批，请确认令牌已获批准（GitHub returned HTTP 403）", []string{"Could not read the job list", "grant the token Actions read access", "HTTP 403"}},
	}
	for _, tc := range tests {
		got := EnglishMessage(tc.message)
		for _, want := range tc.want {
			if !strings.Contains(got, want) {
				t.Errorf("EnglishMessage(%q) = %q, missing %q", tc.message, got, want)
			}
		}
	}
}
