package apps

// Share pinned, copyable workflow fragments between the browser, Mac app and CLI.
// Pass expressions through template data so the HTML parser leaves GitHub syntax intact.
const smartRoute = `jobs:
  route:
    permissions:
      actions: read
      statuses: read
    uses: rx1223/sparemill/.github/workflows/route.yml@3e992a844282325c169f02f9a2f51e1646a442b5
`

// Mirror the saved trust policy in the caller. A PR-only gate can go
// straight to hosted even when no Coordinator is online to decline it.
// Coordinator still checks current permissions for every local allocation.
func smartWorkflow(trusted, matrix bool) string {
	route := smartRoute
	if !trusted || matrix {
		route += "    with:\n"
	}
	if !trusted {
		route += "      allow-pr: false\n"
	}
	if matrix {
		return route + `      slots: 8
  test:
    needs: route
    runs-on: ${{ github.run_attempt == '1' && fromJSON(needs.route.outputs.runners || '[]')[strategy.job-index] || 'ubuntu-latest' }}`
	}
	return route + `  test:
    needs: route
    runs-on: ${{ github.run_attempt == '1' && needs.route.outputs.runner || 'ubuntu-latest' }}`
}
