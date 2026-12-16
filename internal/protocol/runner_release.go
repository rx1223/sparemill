package protocol

// Both the warm image and the issuer must pin exactly the same build.
const RunnerVersion = "2.338.2"

// https://github.com/actions/runner/releases/tag/v2.338.2
var runnerHashes = map[string]string{
	"arm64": "670adb2f268fe21dcbb58b3db0e0aa9d5b3bddfe2c651481336e561ff86de945",
	"x64":   "baebf204307bac6193480852732f0aba2ae97b6c5597c244f4d5558390147c40",
}

func RunnerSHA256(arch string) string { return runnerHashes[arch] }
