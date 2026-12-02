// Parity: dashboard/index.html (1999 lines, embedded byte-for-byte; DASHBOARD-005 disk re-read replaced by go:embed, see testdata/waivers/WP14.json) | DASHBOARD-005, DASHBOARD-035, DASHBOARD-036

// Package dashboard embeds the unified control-room page. The file is the reference dashboard/index.html, unchanged:
// it contains no entry for the removed provider, so nothing had to be cut (DASHBOARD-036).
package dashboard

import _ "embed"

// IndexHTML is the page served for GET / and GET /dashboard.
//
//go:embed index.html
var IndexHTML []byte
