# Boodskap provider for Terraform and OpenTofu

Keep a Space as code: its Things, Boards, Rules, Pages and the rest, in the same repository and the same
review as everything else you run. Apache-2.0.

## Install

```hcl
terraform {
  required_providers {
    boodskap = {
      source = "boodskap/boodskap"
    }
  }
}
```

Then `tofu init` (or `terraform init`). Both registries carry the same releases.

## Set it up

The provider is for one Space and calls the API with one of that Space's API keys.

| In the provider block | Or in the environment | What it is |
| --- | --- | --- |
| `api_url` | `BOODSKAP_API_URL` | The API's address: the part of `YOUR_SPACE_ADDRESS` before `/v1/spaces/`. There is no default. |
| `space` | `BOODSKAP_SPACE` | The Space's key: the ten letters at the end of `YOUR_SPACE_ADDRESS`. |
| `api_key` | `BOODSKAP_API_KEY` | An API key of the Space, with the scopes of what you keep here (`things:write`, `boards:write`, ...). |

Keep the key out of the repository: set `BOODSKAP_API_KEY` where the plan runs.

## A short example

```hcl
provider "boodskap" {}

resource "boodskap_thing" "pump" {
  name  = "pump-1"
  label = "Pump in the yard"
}

resource "boodskap_board" "yard" {
  name = "Yard"
  layout = jsonencode({
    blocks = [{ id = "temp", kind = "number", thing = boodskap_thing.pump.name, signal = "temp" }]
  })
}

resource "boodskap_rule" "too_hot" {
  name = "Pump too hot"
  definition = jsonencode({
    when = [{ kind = "signal", thing = boodskap_thing.pump.name, signal = "temp", op = "over", value = 60 }]
    then = [{ do = "alert" }]
  })
}
```

`examples/main.tf` has one of everything.

## What there is

| Resource | What it keeps |
| --- | --- |
| `boodskap_space_settings` | The Space's own settings: claimed name, time zone, place, the field that names a Thing. Making it adopts the Space as it is; destroying it leaves the Space alone. |
| `boodskap_thing` | A Thing. Its `token` is given once, when it is made, and kept in the state (sensitive). |
| `boodskap_thing_kind` | A kind of Thing and its Signals. |
| `boodskap_thing_group` | A group: Things found by kind, tags or being online. |
| `boodskap_board` | A Board; its `layout` is JSON. |
| `boodskap_rule` | A Rule; its `definition` is JSON. |
| `boodskap_zone` | A zone on the map; its `shape` is JSON. |
| `boodskap_calculated_signal` | A Signal worked out by a formula, for a Thing or a kind. |
| `boodskap_page` | A Page; its `content` is JSON, and `published` says whether visitors can open it. |
| `boodskap_secret` | A secret of the Space. Write-only: see below. |
| `boodskap_api_key` | An API key. Its `secret` is given once and kept in the state (sensitive). |
| `boodskap_member` | A person who already has an account, given a role in the Space by their id. |

| Data source | What it reads |
| --- | --- |
| `boodskap_signals` | The Signals of a Thing: names, types, units. Not their values, which change with every message. |

Import each by its id: `tofu import boodskap_board.yard <id>`. A Thing is imported by its name, a Page by
its path as well, and kinds, groups, Boards, Rules, zones, calculated Signals, secrets and API keys by
their name as well, when exactly one has that name. The Space's settings take the Space's key.

## How it behaves

- **JSON is compared by what it means.** A layout written in another order, with other white space or
  with `1.0` for `1` is no change. What the API fills in for you (a Rule's `urgency`, say) is no change
  either: the provider remembers what the API held after the last apply, and only something that
  differs from that shows in a plan.
- **A change made in the app shows in the next plan**, as a change back to what the configuration says.
- **Updates send `If-Match`** with the version the last plan saw. If something was changed somewhere
  else between the plan and the apply, the API refuses, nothing is overwritten, and the provider says
  to plan again.
- **A planned delete is asked first** (`?dry_run=true`): if the API would refuse it as things are, the
  plan says so as a warning. The API offers a dry run for deletes only, so creates and updates are not
  tried ahead.
- **Something deleted in the app** is gone from the state at the next plan, and planned anew.
- **Secrets are write-only.** The API never gives a secret's value back, so the provider never reads
  it: a value replaced in the app is not noticed. The value you set is in the state, marked sensitive,
  and never printed. A new value replaces the old one in place; Rules that name the secret keep working.
- **A "slow down" is waited out.** When the API answers 429 with `Retry-After`, the provider waits and
  tries again. A plan limit is not waited for: the error names the limit that is reached.
- **Deleted is "Deleted lately".** A Thing, Board or Rule that is destroyed can be brought back in the
  app for 30 days.

A Board's layout, a Rule and a Page's sections are the JSON the API takes; the API's reference has
every field.

## Run the tests

```sh
cd sdks/terraform && go test ./...
```

The acceptance tests start this repository's own API (`apps/simulator/dist/sdk-server.js`, so run
`pnpm build` and `pnpm data:up` first), build the provider and drive the real `tofu` binary against it.
Name another binary with `BOODSKAP_TF_BIN` (for example `terraform`). Without `tofu`, `node` or the
built server they are skipped and say so; the unit tests still run.

To try a local build by hand, point the CLI at it:

```hcl
# ~/.tofurc or ~/.terraformrc
provider_installation {
  dev_overrides {
    "boodskap/boodskap" = "/path/to/the/folder/with/the/built/binary"
  }
  direct {}
}
```

## Publishing

A release is a tag. This folder is copied to the provider's own public repository
(`terraform-provider-boodskap`); a tag `v1.2.3` there runs GoReleaser with `.goreleaser.yml`, which
builds a zip for each system, the `SHA256SUMS` file, its GPG signature and the manifest
(`terraform-registry-manifest.json`: protocol 6), and attaches them to the release.

- The **Terraform Registry** reads releases of the repository once it is added there, with the public
  half of the signing key.
- The **OpenTofu Registry** reads the same releases once the provider (and the same public key) is
  submitted to it.

Nothing else differs between the two: one tag, one set of files.
