#!/usr/bin/env python3
"""Generate G1 contract matrix and G2 gap tracker from report/evidence/g1_g2_raw.json."""
import json, collections, sys, os
root = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
data = json.load(open(os.path.join(root, 'evidence', 'g1_g2_raw.json')))
commit = sys.argv[1] if len(sys.argv) > 1 else 'unknown'
esc = lambda s: (s or '').replace('|', '\\|').replace('\n', ' ')
g1 = [f"# G1 — Original Behavioral Contract Matrix (`/root/wrapper`)\n\n- Date: 2026-12-01\n- wrappers-go commit: `{commit}`; reference HEAD recorded in `evidence/g0_wrapper_integrity_baseline.txt`\n- Method: 13 parallel read-only extraction agents (code + tests + docs of active scope only; blackbox/opencode/coarena never read; no .env/db/log reads). Raw: `evidence/g1_g2_raw.json`.\n- Scope: nvidia-python, nous, openrouter, common, model-registry, dashboard, deployment. Coarena excluded by owner decision (2026-12-01).\n- Verification status column = Go parity status from G2 (no item is VERIFIED PARITY yet).\n"]
g2 = [f"# G2 — Go Implementation Audit & Compatibility Gap Tracker\n\n- Date: 2026-12-01\n- Commit: `{commit}`\n- Method: one mapping agent per area read Go code for every G1 contract, ran focused probes; classification rules: VERIFIED PARITY requires an asserting Go test.\n"]
tot = collections.Counter(); rows_sum = []
for a in data:
    m = {x['id']: x for x in a['mapping']['mappings']}
    c = collections.Counter(x['status'] for x in m.values()); tot += c
    rows_sum.append(f"| {a['area']} | {len(a['contracts'])} | " + " | ".join(str(c.get(k, 0)) for k in ['VERIFIED PARITY','IMPLEMENTED BUT UNVERIFIED','PARTIAL','MISSING','INCOMPATIBLE']) + f" | {len(a['mapping']['extra_defects'])} |")
    g1.append(f"\n## {a['area']}\n\n| ID | Title | Original location | Expected behavior | API/provider | Test method | Severity | Status |\n|---|---|---|---|---|---|---|---|")
    for ct in a['contracts']:
        st = m.get(ct['id'], {}).get('status', 'UNMAPPED')
        g1.append(f"| {ct['id']} | {esc(ct['title'])} | {esc(ct['original_location'])} | {esc(ct['expected_behavior'])} | {esc(ct['api_or_provider'])} | {esc(ct['test_method'])} | {ct['severity']} | {st} |")
    g2.append(f"\n## {a['area']}\n\n| ID | Status | Go location | Gap | Fix hint |\n|---|---|---|---|---|")
    for ct in a['contracts']:
        x = m.get(ct['id'], {})
        g2.append(f"| {ct['id']} | {x.get('status','UNMAPPED')} | {esc(x.get('go_location'))} | {esc(x.get('gap'))} | {esc(x.get('fix_hint'))} |")
    if a['mapping']['extra_defects']:
        g2.append(f"\n### Extra defects ({a['area']})\n\n| Severity | Title | Location | Detail |\n|---|---|---|---|")
        for d in sorted(a['mapping']['extra_defects'], key=lambda d: ['critical','high','medium','low'].index(d['severity'])):
            g2.append(f"| {d['severity']} | {esc(d['title'])} | {esc(d['location'])} | {esc(d['detail'])} |")
summary = ["\n## Summary\n", "| Area | Contracts | Verified | Impl-unverified | Partial | Missing | Incompatible | Extra defects |", "|---|---|---|---|---|---|---|---|"] + rows_sum
summary.append(f"| **TOTAL** | **{sum(len(a['contracts']) for a in data)}** | " + " | ".join(f"**{tot.get(k,0)}**" for k in ['VERIFIED PARITY','IMPLEMENTED BUT UNVERIFIED','PARTIAL','MISSING','INCOMPATIBLE']) + f" | **{sum(len(a['mapping']['extra_defects']) for a in data)}** |")
g1[1:1] = summary; g2[1:1] = summary
open(os.path.join(root, 'G1_ORIGINAL_CONTRACT_MATRIX.md'), 'w').write("\n".join(g1) + "\n")
open(os.path.join(root, 'G2_GO_AUDIT_GAP_TRACKER.md'), 'w').write("\n".join(g2) + "\n")
