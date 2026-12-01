# Fixture design

### 6.1 Work package table

| WP | Wave | Title | Owned paths | depends_on |
|---|---|---|---|---|
| WP00 | 0 | Reset | `go.mod` | - |
| WP02 | 1 | Harness | `internal/testkit/**` | WP00 |
| WP06 | 1 | httpx | `internal/httpx/**` | WP00 |

### 6.2 G1 contract coverage per work package

| WP | # | G1 contract IDs |
|---|---|---|
| WP00 | 0 | enabling WP (no owned IDs) |
| WP02 | 1 | DEPLOY 007 |
| WP06 | 6 | AUTH 001-003; HOT 001-002, 003 |

### 6.4 Contracts explicitly excluded, and partial waivers

Excluded (informational):

| ID | Reason |
|---|---|
| AUTH-004 | informational only |
| DEPLOY-021 | dev supervisor |

Owner-decision waivers on contracts that stay in scope:

| ID | Waiver | WP |
|---|---|---|
| HOT-003 | something | WP06 |

### 6.5 Other
