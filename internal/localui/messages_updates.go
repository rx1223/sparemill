package localui

var updateEnglish = map[string]string{
	"安装 v%s 需要 macOS 授权。点「空闲时安装」并按系统提示确认。": "macOS approval is required for v%s. Select Install When Idle and confirm the system prompt.",
	"可用版本已变更，请重新检查更新。":                     "The available version changed. Check for updates again.",
	"有可用更新 v%s。": "Update v%s is available.",
	"更新检查暂时受限。":  "Update checks are temporarily rate limited.",
	"无法保存重试时间，退出应用后可能需要再次等待。":                     "Could not save the retry time. You may need to wait again after reopening the app.",
	"更新清单与该版本的安装文件不匹配":                            "The update manifest does not match this release. No update was installed.",
	"正在检查 GitHub 上的 SpareMill 更新…":                "Checking GitHub for SpareMill updates…",
	"已检查 GitHub 发布的 v%s，当前没有更新的兼容版本。":             "Checked v%s on GitHub. No newer compatible update is available.",
	"暂时无法验证或下载 SpareMill 更新。请检查网络或前往 GitHub 发布页。": "Could not verify or download this update. Check your connection or visit SpareMill releases on GitHub.",
	"无法读取 SpareMill 的 GitHub 发布，请检查网络或稍后重试。":      "Could not reach the SpareMill update service. Check your internet connection or try again later.",
	"暂时无法公开访问 rx1223/sparemill，请稍后重试。":            "The SpareMill update feed is unavailable. Try again later.",
	"GitHub 暂时限制了更新检查，请稍后再试。":                     "GitHub is rate limiting update checks. Try again later.",
	"SpareMill 发布页暂时没有此应用的签名更新。":                  "No signed update for this app is available on the SpareMill releases page yet.",
}
