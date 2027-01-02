# truenas-mcp - a TrueNAS MCP server, CLI and Go SDK

[![GitHub release](https://img.shields.io/github/v/release/katbyte/truenas-mcp?color=blueviolet)](https://github.com/katbyte/truenas-mcp/releases/latest)
[![Go Version](https://img.shields.io/github/go-mod/go-version/katbyte/truenas-mcp?color=00ADD8)](https://github.com/katbyte/truenas-mcp/blob/main/go.mod)
![build](https://github.com/katbyte/truenas-mcp/actions/workflows/build.yaml/badge.svg)
![tests](https://github.com/katbyte/truenas-mcp/actions/workflows/pr-tests.yaml/badge.svg)
![acceptance](https://github.com/katbyte/truenas-mcp/actions/workflows/pr-acceptance.yaml/badge.svg)
![lint](https://github.com/katbyte/truenas-mcp/actions/workflows/pr-golangci-lint.yaml/badge.svg)
[![coverage](https://img.shields.io/endpoint?url=https://raw.githubusercontent.com/katbyte/truenas-mcp/badges/coverage.json)](https://github.com/katbyte/truenas-mcp/actions/workflows/coverage.yaml)

An [MCP](https://modelcontextprotocol.io) server, CLI and Go SDK for looking after a [TrueNAS](https://www.truenas.com) from Claude Code, Claude Desktop, or any other MCP client.

**It was made mainly to get a Go SDK for [truenas-exporter](https://github.com/katbyte/truenas-exporter).** A server with a tool for much of the NAS tests an SDK far harder than an exporter that reads a handful of things. So the SDK lives here, and the exporter imports it.

**This is being built.** What works today is the Go connection to a TrueNAS, a typed client with a method for every API call, a stand-in NAS to test against, and an MCP server that reads most of a NAS and audits it, and changes what holds and protects its data, what it shares and which services run. The tools that change the rest of a NAS are being built.

**Detection is code, correction is judgment.** The audits only report what is wrong. Nothing on a NAS is changed unless a separate tool is asked to change it.

## Install

```bash
brew install katbyte/tap/truenas-mcp
```

Or take a binary from [the releases](https://github.com/katbyte/truenas-mcp/releases), run the image `ghcr.io/katbyte/truenas-mcp`, or build it with `make install`. It needs a TrueNAS 25.04 or later.

Every release is signed with cosign and carries a record of how it was built. To check a download, or the image:

```bash
gh attestation verify truenas-mcp_*_linux_amd64.tar.gz --repo katbyte/truenas-mcp
gh attestation verify oci://ghcr.io/katbyte/truenas-mcp:latest --repo katbyte/truenas-mcp
```

## Quick start

Make an API key in the TrueNAS interface (Credentials, then API Keys), and note the user it is made for.

```bash
export TRUENAS_SERVER=nas.example.net
export TRUENAS_USERNAME=mcp
export TRUENAS_TOKEN=...   # the API key
truenas-mcp info
```

A TrueNAS comes with a certificate nothing trusts. Download it (Credentials, then Certificates) and pass it with `--certificate-file`. [Connecting](docs/connecting.md) has the other ways, and how the key is kept safe.

Register the server with Claude Code. It only reads unless `--enable-write` is given.

```bash
claude mcp add truenas -e TRUENAS_SERVER=nas.example.net -e TRUENAS_USERNAME=mcp -e TRUENAS_TOKEN=... -- truenas-mcp serve
```

## What is here

| | |
|---|---|
| `sdk/truenasrpc` | the connection to a TrueNAS |
| `sdk/truenas` | a typed client with a method for every API call, generated from TrueNAS's own description |
| `sdk/truenastest` | a stand-in TrueNAS for tests |
| `tools` | the MCP tools, and which of them a session gets |
| `truenas-mcp serve` | the MCP server, over stdio or HTTP |
| `truenas-mcp tools` | lists the tools the flags would load, with no NAS |
| `truenas-mcp info` | checks an address, a certificate and a key |

What is coming: the tools that change the rest of a NAS, each with a dry run.

## Toolsets

A session loads `core` and `audit` unless `--toolsets` names others, or `all`. It only reads until `--enable-write` is given, and removes nothing until `--enable-delete` is given as well. With `--ask` beside them, each change and delete waits for your yes at the client. [Tools](docs/tools.md) lists every tool, what it needs to load, and what each set costs a client.

| toolset | what it covers |
|---|---|
| `core` | which NAS this is, its pools and datasets, and its alerts |
| `audit` | what is wrong, from every audit below |
| `alerts` | dismiss an alert, and bring it back |
| `storage` | make, change and remove datasets and volumes |
| `disks` | the disks, with the pool each is in and how warm it is |
| `protection` | snapshots, taken, gone back to and removed; the tasks that take them and scrub the pools, made, changed and run; and the tasks that copy data elsewhere |
| `shares` | SMB and NFS shares, made, changed and removed, and iSCSI targets with what they offer |
| `services` | the services, started, stopped and set to start with the NAS |
| `apps` | the apps the NAS runs in containers |
| `vms` | the virtual machines |
| `networking` | the interfaces with their addresses, and the name, gateways and name servers |
| `accounts` | the users and groups |

## Audits

Each audit only reports, and changes nothing. [Audits](docs/audits.md) has every rule.

| audit | what it catches |
|---|---|
| `audit_all` | every audit below at once, counted by audit and severity: where to start |
| `audit_pools` | an unhealthy pool, a disk gone or counting errors, a scrub that found errors, a pool not scrubbed lately or with no scrub task |
| `audit_space` | a pool past 80% full, a dataset near or at its quota or refquota |
| `audit_disks` | a disk too hot for its kind or past its maker's limit, a disk whose SMART checks failed or report errors |
| `audit_tasks` | a snapshot task, replication, copy task, cloud sync or cloud backup that failed, is held, copies a locked dataset or is switched off |
| `audit_system` | an alert the NAS raised, a certificate run out or running out, a service set to start that is stopped, an update waiting |

## Settings

| flag | environment | what it is |
|---|---|---|
| `--server` | `TRUENAS_SERVER` | the NAS's address, or `unix://` on the NAS itself |
| `--username` | `TRUENAS_USERNAME` | the user the API key was made for |
| `--token` | `TRUENAS_TOKEN` | the API key |
| `--token-file` | `TRUENAS_TOKEN_FILE` | a file holding the key, in place of `--token` |
| `--certificate-file` | `TRUENAS_CERTIFICATE_FILE` | the NAS's own certificate, as a PEM file |
| `--ca-file` | `TRUENAS_CA_FILE` | the authority that signed the NAS's certificate |
| `--skip-certificate-check` | `TRUENAS_SKIP_CERTIFICATE_CHECK` | take whatever certificate the NAS shows |
| `--send-key-unchecked` | `TRUENAS_SEND_KEY_UNCHECKED` | send the key to an unchecked NAS older than 26 |
| `--no-channel-binding` | `TRUENAS_NO_CHANNEL_BINDING` | for a NAS behind a reverse proxy |
| `--enable-write` | `TRUENAS_ENABLE_WRITE` | load the tools that change something |
| `--enable-delete` | `TRUENAS_ENABLE_DELETE` | load the tools that delete too; needs `--enable-write` |
| `--ask` | `TRUENAS_ASK` | ask you at the client before each change or delete; needs `--enable-write` |
| `--toolsets` | `TRUENAS_TOOLSETS` | which groups of tools to load; `core` and `audit` by default, `all` for every one |
| `--allow-tools`, `--deny-tools` | `TRUENAS_ALLOW_TOOLS`, `TRUENAS_DENY_TOOLS` | add or take away tools by name |
| `--listen` | `TRUENAS_LISTEN` | serve over HTTP on this address, in place of stdio |
| `--auth-token` | `TRUENAS_AUTH_TOKEN` | the token an HTTP client must send |
| `--config` | `TRUENAS_CONFIG` | read settings from this file, in place of `~/.truenas-mcp` |
| `--log` | `TRUENAS_LOG` | `INFO`, `DEBUG` or `TRACE` |

The same settings can go in a `.truenas-mcp` file in your home directory, as `SERVER=...` or `CERTIFICATE_FILE=...` lines. `--config` names another file to read in its place, and a name in the file that is no setting stops the start.

## Use it from Go

```go
nas, err := truenasrpc.New("nas.example.net", truenasrpc.APIKey("metrics", key), truenasrpc.WithCertificateFile("nas.pem"))
if err != nil {
	return err
}
defer nas.Close()

var info struct {
	Version string `json:"version"`
}
err = nas.Call(ctx, "system.info", nil, &info)
```

One connection is shared by any number of calls. It reconnects by itself, and it never writes the key to a log. The typed client calls through it: `client.New(nas)`, then `typed.System.Info(ctx)`. [Using the connection from Go](docs/sdk.md) covers the typed client, long jobs, events, files, and how it compares with TrueNAS's own Go client.

## How this is built

- I set the design, the scope and the rules, and decide what stays.
- The SDK is tested against a real TrueNAS in a virtual machine, started clean for every run. The tools get a machine of their own, and every tool must answer in that run or it fails.
- Every read the API has that needs no argument is called and checked against the API's own description.
- The test NAS is given real problems to see how it reports them: a dead disk, a disk that gives back what was never written, a full dataset, copies whose other end goes away, a restart.
- Everything truenas-exporter asks a NAS is asked the same way, with a key that may only read.
- Each run counts how much of the API it called: about two thirds of its 769 methods so far. Not every method has a live test yet.
- CI runs on every push to main: build, unit tests with the race detector, the live tests, golangci-lint, CodeQL, govulncheck, a Trivy scan of the binary, zizmor, actionlint, yamllint, shellcheck, typos, markdownlint, and a check of the vendored dependencies.

## More

- [Tools](docs/tools.md): every tool by toolset, what it needs to load, and what each set costs a client
- [Audits](docs/audits.md): every rule each audit holds a NAS to
- [Connecting to a TrueNAS](docs/connecting.md): certificates, and how the key is used
- [Using the connection from Go](docs/sdk.md): jobs, events, files, and TrueNAS's own client compared
- [Development](docs/development.md): the checks, and the live tests against a real TrueNAS
- [What TrueNAS says about its API, and what it leaves out](api-defs/README.md): every surprise a real NAS gave, with the test that holds it
- [Contributing](CONTRIBUTING.md) and [the changelog](CHANGELOG.md)
