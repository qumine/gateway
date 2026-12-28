<p align="center">
  <a href="https://gateway.qumine.io/"><img src="docs/assets/logo.png" width="112" height="112" alt="QuMine Gateway home, a glowing obsidian portal flanked by lanterns"></a><br>
  <img src="docs/assets/wordmark.svg" width="288" alt="QuMine Gateway">
</p>

<p align="center"><strong>Give each Minecraft server its own hostname on one public IP.</strong></p>

<p align="center">
  <a href="https://gateway.qumine.io/">Website</a> ·
  <a href="https://gateway.qumine.io/docs/">Documentation</a> ·
  <a href="https://gateway.qumine.io/docs/helm/">Helm</a> ·
  <a href="https://gateway.qumine.io/docs/reference/">Reference</a> ·
  <a href="https://discord.gg/BaHJGws575">Discord</a> ·
  <a href="CONTRIBUTING.md">Contribute</a>
</p>

<p align="center">
  <a href="https://github.com/qumine/gateway/actions/workflows/dev-release.yml"><img src="https://github.com/qumine/gateway/actions/workflows/dev-release.yml/badge.svg?branch=main&amp;event=push" alt="Dev Release on main"></a>
  <a href="go.mod"><img src="https://img.shields.io/badge/Go-1.27.5%2B-007d9c" alt="Go 1.27.5 or later"></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-Apache--2.0-22863a" alt="Apache 2.0 license"></a>
</p>

## Quickstart

[**Route your first server →**](https://gateway.qumine.io/docs/)

You need a Minecraft Java server behind a Kubernetes Service. If you don't have one, start with the [QuMine Server quickstart](https://server.qumine.io/docs/). You then install Gateway with Helm, create a `MinecraftRoute` and join your world locally before you change DNS.

## What can I do with Gateway?

| I want to… | Guide |
| --- | --- |
| Give two worlds their own addresses | [Route multiple servers](https://gateway.qumine.io/docs/routing/) |
| Publish only selected namespaces | [Public access](https://gateway.qumine.io/docs/helm/#public-access) |
| Connect Bedrock players to a native server or Geyser | [Bedrock and cross-play](https://gateway.qumine.io/docs/bedrock/) |
| Let Java players wait while a controller starts their world | [Wake and transfer](https://gateway.qumine.io/docs/hold/) |
| Run voice chat on one shared UDP port | [Simple Voice Chat](https://gateway.qumine.io/docs/voice/) |
| Check Gateway health or diagnose a failed join | [Monitoring](https://gateway.qumine.io/docs/monitoring/) · [Troubleshooting](https://gateway.qumine.io/docs/troubleshooting/) |

Gateway routes Java clients from [Minecraft 1.3](https://gateway.qumine.io/docs/connections/#java) and [Bedrock clients from 26.60](https://gateway.qumine.io/docs/bedrock/). The game server authenticates players. [QuMine Operator](https://operator.qumine.io/docs/) is optional and can manage routes and start sleeping servers.

[Latest release](https://github.com/qumine/gateway/releases/latest) · [Helm values](https://gateway.qumine.io/docs/values/) · [Verify a release](https://gateway.qumine.io/docs/releases/#verify-a-release) · [Changelog](CHANGELOG.md) · [Security](SECURITY.md) · [Documentation source](docs/quickstart.md)
