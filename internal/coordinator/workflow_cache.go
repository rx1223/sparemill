package coordinator

import "fmt"

// CacheRecipe contains complete steps to place after checkout. GitHub Actions
// owns the cache. No directory or credential survives on the employee's Mac.
type CacheRecipe struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	YAML  string `json:"yaml"`
}

const (
	cacheAction = "55cc8345863c7cc4c66a329aec7e433d2d1c52a9" // actions/cache v6.1.0
	cacheScope  = "sparemill-v1-${{ github.repository_id }}-${{ github.job }}-${{ runner.os }}-${{ runner.arch }}"
	cacheWrite  = "github.event_name == 'push' && !github.event.deleted && github.ref == format('refs/heads/{0}', github.event.repository.default_branch)"
	nodeSetup   = `      - uses: actions/setup-node@8fccf151e3ba8038c300f83b40c8fd1e94f9c5ce # v7.2.0
        with:
          node-version: '24'
          package-manager-cache: false
`
)

// Split restore from save. PRs and manual runs can reuse an existing cache,
// but only pushes to the default branch can create one. Save immediately
// after installation, before build and test steps touch the working tree.
// Pin the restore key before installation can change the dependency files.
func dependencyRecipe(id, title, setup, path, files, install string) CacheRecipe {
	steps := setup + fmt.Sprintf(`      - uses: actions/cache/restore@%[1]s # v6.1.0
        id: sparemill_%[2]s
        if: ${{ hashFiles(%[3]s) != '' }}
        continue-on-error: true
        with:
          path: %[4]s
          key: %[5]s-%[2]s-${{ hashFiles(%[3]s) }}
      - run: %[6]s
      - uses: actions/cache/save@%[1]s # v6.1.0
        if: >-
          ${{ %[7]s &&
              steps.sparemill_%[2]s.outputs.cache-primary-key != '' &&
              steps.sparemill_%[2]s.outputs.cache-hit != 'true' }}
        continue-on-error: true
        with:
          path: %[4]s
          key: ${{ steps.sparemill_%[2]s.outputs.cache-primary-key }}
`, cacheAction, id, files, path, cacheScope, install, cacheWrite)
	return CacheRecipe{ID: id, Title: title, YAML: steps}
}

// Use the GitHub cache service v2 with a docker-container builder. Never
// export an image to a registry or write build records as a side effect.
// mode=min exports only layers used by the final image.
const dockerCacheSteps = `      - uses: docker/setup-buildx-action@f87e5991a6d7451dcb8d9637bfbc97413f497069 # v4.4.1
        with:
          driver: docker-container
          cache-binary: false
      - uses: docker/build-push-action@c3c9e263c25d99ce0380d002d59b67737d91b0dc # v7.4.0
        env:
          DOCKER_BUILD_RECORD_UPLOAD: 'false'
          DOCKER_BUILD_SUMMARY: 'false'
        with:
          context: .
          tags: sparemill-ci:local
          load: true
          push: false
          cache-from: type=gha,version=2,scope=` + cacheScope + `-docker
          cache-to: >-
            ${{ ` + cacheWrite + ` &&
                format('type=gha,version=2,scope=sparemill-v1-{0}-{1}-{2}-{3}-docker,mode=min,ignore-error=true',
                       github.repository_id, github.job, runner.os, runner.arch) || '' }}
`

// CacheRecipes returns independent, ready-to-copy examples for Linux jobs.
// These paths intentionally omit .npmrc, pip.conf, Git credentials, Docker
// config, and the checkout. Cache contents must be safe for readers of PRs.
func CacheRecipes() []CacheRecipe {
	return []CacheRecipe{
		dependencyRecipe("npm", "npm", nodeSetup,
			"~/.cache/sparemill/npm/_cacache", "'package-lock.json'", `npm ci --cache "$HOME/.cache/sparemill/npm"`),
		dependencyRecipe("pnpm", "pnpm", nodeSetup+`      - uses: pnpm/action-setup@73e46992e05b19abd31f2f3c20e0e7370d762115 # v6.1.1
        with:
          cache: false
`, "~/.cache/sparemill/pnpm", "'pnpm-lock.yaml'", `pnpm install --frozen-lockfile --store-dir "$HOME/.cache/sparemill/pnpm"`),
		dependencyRecipe("pip", "Python · pip", `      - uses: actions/setup-python@6d4fd22b20465ccc0f7354476588e8df7c9ca0e0 # v7.1.0
        with:
          python-version: '3.12'
`, "~/.cache/sparemill/pip", "'requirements.txt'", `python -m pip install --cache-dir "$HOME/.cache/sparemill/pip" -r requirements.txt`),
		dependencyRecipe("go", "Go", `      - uses: actions/setup-go@d8cbb8045d7f43706b9177cceb36c1f91a6644d5 # v7.1.0
        id: sparemill_go_setup
        with:
          go-version-file: go.mod
          cache: false
`, "${{ steps.sparemill_go_setup.outputs.GOMODCACHE }}/cache/download", "'go.mod', 'go.sum'", "go mod download"),
		{ID: "docker", Title: "Docker · BuildKit", YAML: dockerCacheSteps},
	}
}
