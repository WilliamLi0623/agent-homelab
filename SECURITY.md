# Security

Agent Homelab is an experimental control plane, not a supported product. No release is
supported yet; only the tip of `main` receives fixes.

## Reporting a vulnerability

Report privately through GitHub's private vulnerability reporting: open the
repository's **Security** tab and choose **Report a vulnerability**. Only you and the
repository's maintainers can see the report. Do not open a public issue, pull request
or discussion for a suspected vulnerability or leaked value, and do not include the
sensitive value itself in the report: name the file, commit and category instead.

If the **Report a vulnerability** button is not available, open a public issue
titled "Security contact request" that contains no details at all. The maintainer
will reply there with a private way to send the report. No personal e-mail
address is published for this purpose.

This is a single-maintainer project: there is no response-time guarantee, bug
bounty or coordinated-disclosure schedule. Reports are handled as time allows.

## What must never be committed

Never commit, and never put in a commit message, branch name, PR text or agent prompt:

- credentials of any kind: API keys, PATs, OAuth or session tokens, cookies, Codex
  `auth.json` contents, Proxmox/Kubernetes/CC Hub tokens, `.env` secret values, one-time
  device-login codes;
- private keys and the host paths where key or token files live (use an environment
  variable name such as `CCH_KEY_FILE` instead);
- private topology: internal IPv4/IPv6 addresses (RFC 1918, 100.64/10 tailnet or
  CGNAT, ULA), private hostnames and domains, SSH config aliases, tunnel IDs, account or
  workspace IDs;
- personal identifiers: real names in paths, usernames, account emails, browser
  profiles. Every pushed commit must use a GitHub noreply address as author and
  committer. Unpushed local commits that carry another address must be remapped by the
  owner before any push (B15 in `docs/CURRENT_STATE.md`); agents do not rewrite them.

Use documentation values instead: `192.0.2.0/24`, `example.invalid`, `<user>`,
`pve-node`, `<pve-ssh-alias>`, `<tunnel-id>`. Real values are deployment configuration
supplied through environment variables or root-owned `0600` files outside the
repository.

## Runtime boundaries

Runtime credentials belong outside the repository with restrictive filesystem
permissions. The execution VM and dynamic workers must not receive Proxmox credentials,
a hypervisor SSH private key, host filesystem mounts, or a Docker socket. Runner writable
roots stay narrow. The full model is in [docs/security.md](docs/security.md) and
[docs/threat-model.md](docs/threat-model.md).

## Checks

- Every commit: `bash scripts/check-public-hygiene.sh` (tracked tree).
- Every push: `bash scripts/check-commit-identity.sh <base>..<tip>` (author and committer
  metadata).
- Before release or publication: hosted CI including a gitleaks scan of the outgoing
  range, `tools/publish/verify_tree.py` over a clean tree of the commit (see the
  [public repository checklist](docs/maintainers/public-repo-checklist.md)), plus a
  manual review of examples and docs for topology leakage.

## If something leaks

1. Treat the value as compromised: rotate or revoke it first.
2. Remove it from the tree with a normal commit and extend the hygiene check so it
   cannot return.
3. Maintainers record it as a blocker in `docs/CURRENT_STATE.md` by category and
   location only, never the value.
4. History rewrites, force-pushes and GitHub cache purges need the owner's explicit
   confirmation for that exact action. Earlier clones and forks keep old objects, so
   rotation, not rewriting, is the real fix.

History note: published history was rewritten on 2026-10-05 to remove private topology
and personal identifiers (B1). Residual values found afterwards are tracked as B14.
