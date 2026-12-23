# Release HostKit v1.0.0

This document is the operator checklist for tagging and publishing `v1.0.0`. Do not create or push the git tag until the acceptance pull request is merged to `main`.

## Preconditions

1. Confirm [ACCEPTANCE-v1.0.0.md](ACCEPTANCE-v1.0.0.md) is on `main`.
2. Confirm all 12 GitHub Actions CI jobs passed on the merge commit.
3. Complete the operator live checks that the target deployment needs (public DNS/ACME, IdP, SMTP, Stripe or payment gateway, mail, backups).
4. Read [CHANGELOG.md](../CHANGELOG.md) and [UPGRADE.md](UPGRADE.md).

## Tag the release

From a clean checkout of the merged `main` commit:

```sh
git fetch origin main
git checkout main
git pull --ff-only origin main
git status
git rev-parse HEAD
git tag -s v1.0.0 -m "HostKit v1.0.0"
git push origin v1.0.0
```

If signed tags are unavailable, use an annotated tag:

```sh
git tag -a v1.0.0 -m "HostKit v1.0.0"
git push origin v1.0.0
```

Create the GitHub release from that tag and attach the changelog notes.

## Checksums

Publish SHA-256 checksums for the source archives GitHub creates for the tag:

```sh
curl -fsSLO https://github.com/grazianognoll/hostkit/archive/refs/tags/v1.0.0.tar.gz
curl -fsSLO https://github.com/grazianognoll/hostkit/archive/refs/tags/v1.0.0.zip
sha256sum v1.0.0.tar.gz v1.0.0.zip
```

Record both hashes in the GitHub release notes. Operators should verify the archive before running the installer:

```sh
curl -fsSLO https://github.com/grazianognoll/hostkit/archive/refs/tags/v1.0.0.tar.gz
sha256sum -c - <<'EOF'
<published-sha256>  v1.0.0.tar.gz
EOF
tar -tzf v1.0.0.tar.gz >/dev/null
sudo HOSTKIT_REF=v1.0.0 bash hostkit-1.0.0/scripts/install.sh --yes --domain panel.example.com --email ops@example.com
```

The archive unpacks to `hostkit-1.0.0/` for tag `v1.0.0`.

## Release checklist

- [ ] Acceptance record reviewed
- [ ] CI green on the `main` merge commit
- [ ] Operator live checks completed for the target deployment
- [ ] Annotated or signed `v1.0.0` tag pushed
- [ ] GitHub release published with changelog and SHA-256 hashes
- [ ] Fresh install from the tag archive succeeds through `/setup`
- [ ] Upgrade from the previous `main` deployment follows [UPGRADE.md](UPGRADE.md)
- [ ] Rollback artifacts and database backups retained until the new deployment is accepted

## Upgrade and rollback

Use matching agent, backend, and frontend builds from `v1.0.0`. Apply migrations, restart the agent and API together, then run doctor. Schema changes are forward-only: roll back by restoring the pre-upgrade database and matching binaries. Details are in [UPGRADE.md](UPGRADE.md).
