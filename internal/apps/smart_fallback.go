package apps

// Share pinned, copyable workflow fragments between the browser, Mac app and CLI.
// Pass expressions through template data so the HTML parser leaves GitHub syntax intact.
const smartRoute = `jobs:
  route:
    permissions:
      actions: read
      statuses: read
    uses: rx1223/sparemill/.github/workflows/route.yml@a071bd27a8da936687f973283ee004f6830c25c0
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
    runs-on: ${{ needs.route.result == 'success' && needs.route.outputs.attempt == github.run_attempt && fromJSON(needs.route.outputs.runners || '[]')[strategy.job-index] || 'ubuntu-latest' }}`
	}
	return route + `  test:
    needs: route
    runs-on: ${{ needs.route.result == 'success' && needs.route.outputs.attempt == github.run_attempt && needs.route.outputs.runner || 'ubuntu-latest' }}`
}
