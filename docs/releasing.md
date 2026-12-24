# Releasing

A `v*` tag on `main` builds `SQLite MCP.app` for Apple silicon, signs it with a Developer ID Application certificate, and publishes `sqlite-mcp-darwin-arm64.tar.gz` with its checksum and a GitHub attestation.

```sh
git tag v0.1.0 origin/main && git push origin v0.1.0
```

[release.yml](../.github/workflows/release.yml) splits the work so that the signing key never shares a runner with code that isn't Apple's, GitHub's or AWS's:

| Job | Runs | Holds the key |
| --- | --- | --- |
| `build` | the tests, GoReleaser, and the bundle itself, signed ad hoc | no |
| `sign` | the AWS CLI to fetch the key, then `codesign` on the bundle `build` made, without running it | yes |
| `publish` | the attestation and the release | no |

Nobody has to approve a run. What protects the key is who can push a `v*` tag.

## Signing identity

The designated requirement names the team instead of the certificate, so a renewed certificate still matches:

```sh
codesign -d -r- "SQLite MCP.app"
# designated => anchor apple generic and identifier "com.bendrucker.sqlite-mcp" and certificate leaf[subject.OU] = "<TEAM_ID>"
```

macOS stores the Files & Folders grant against the bundle ID and that requirement. It follows the signature, not the path, so each version can live in its own folder.

| Change | Grant |
| --- | --- |
| Next release, any folder | kept |
| Release after a certificate renewal, same team | expected to be kept, since the requirement still matches |
| Self-signed or ad hoc build under the same bundle ID | turned off, for releases too |
| First release after a self-signed build | turned off once |

Turn it back on under System Settings > Privacy & Security > Files & Folders. That needs someone at the Mac: macOS shows no prompt to a launchd agent.

## Locked builds

GoReleaser sets the `locked` build tag, which removes `-config`, `-allow-same-user` and `check-pack` and fixes the config to one only root can change. The grant follows the signature, so every build signed with this identity has it, old versions included. Never sign one without the tag. The `build` job runs [test-locked.sh](../scripts/test-locked.sh) on the bundle to check it.

## Gatekeeper

Releases aren't notarized. Gatekeeper assesses only files marked `com.apple.quarantine`, which mise, `gh` and `curl` don't set. A browser download is marked and refused. Notarizing would add an App Store Connect key for the `sign` job to hold.

## Setup

The certificate, its private key and the `.p12` password live in one AWS Secrets Manager secret, so this repo holds no copy. The `sign` job trades its GitHub OIDC token for a role that can read that secret and nothing else, and the role trusts only the `release` environments it names.

[bendrucker/infrastructure](https://github.com/bendrucker/infrastructure/tree/main/bootstrap#signing-certificate) defines the secret and the role, and has the commands that load the certificate.

The `release` environment holds three variables and no secrets:

| Variable | Value |
| --- | --- |
| `AWS_ROLE_ARN` | the role that reads the certificate, set by Terraform |
| `SIGNING_CERT_SHA1` | the certificate's SHA-1 fingerprint |
| `SIGNING_TEAM_ID` | the Apple Developer team ID |

The key signs every app from the team, [Tailgate](https://github.com/bendrucker/tailgate) included, so a leak here is a leak there. Three settings keep it hard to reach:

- The `release` environment accepts only `v*` tags.
- A tag ruleset lets only the maintainer create, move or delete `v*` tags.
- Immutable releases are on, so a published asset can't change.
