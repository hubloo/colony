#!/usr/bin/env bash
# The tests with the race detector and the coverage threshold of CI: 90 % of statements, the entry
# point (main.go), the generated code (mocks, gen) and the contract suites below left out.
set -euo pipefail

threshold=90
# The contract suites, run by the tests of each implementation, as <domain>/<domain>test under
# internal/. A new suite is added here and in docs/conventions/testing.md.
suites=(agenthook/agenthooktest autostart/autostarttest cloner/clonertest confinement/confinementtest
  device/devicetest doctor/doctortest env/envtest event/eventtest generated/generatedtest git/gittest
  machine/machinetest proc/proctest run/runtest services/servicestest tool/tooltest
  toolchain/toolchaintest transport/transporttest userenv/userenvtest worktree/worktreetest)

excluded='^github\.com/hubloo/colony/main\.go:|/mocks/|/gen/'
# The bash of macOS, 3.2, refuses "${suites[@]}" on an empty list under set -u.
for suite in ${suites[@]+"${suites[@]}"}; do
  excluded+="|/internal/${suite}/[^/]+\\.go:"
done

go test -race -covermode=atomic -coverprofile=coverage.out.raw ./...
grep -vE "${excluded}" coverage.out.raw >coverage.out
total="$(go tool cover -func=coverage.out | awk '/^total:/ { sub("%", "", $3); print $3 }')"
echo "coverage: ${total}% of statements (threshold ${threshold}%)"
awk -v total="$total" -v threshold="$threshold" 'BEGIN { exit !(total + 0 >= threshold) }' || {
  echo "coverage below ${threshold}%: test what the change added" >&2
  exit 1
}
