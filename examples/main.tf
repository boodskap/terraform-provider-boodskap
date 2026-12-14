# SPDX-License-Identifier: Apache-2.0
# A Space kept as code: a Thing, a Board that shows it, and a Rule that watches it.
#
# Set three things before `tofu plan` (or `terraform plan`):
#   BOODSKAP_API_URL  the API's address
#   BOODSKAP_SPACE    the Space's key, the ten letters at the end of YOUR_SPACE_ADDRESS
#   BOODSKAP_API_KEY  an API key of that Space

terraform {
  required_providers {
    boodskap = {
      source = "boodskap/boodskap"
    }
  }
}

provider "boodskap" {}

variable "chat_address" {
  description = "Where the Rule's chat message goes. Never written into this file."
  type        = string
  sensitive   = true
}

resource "boodskap_space_settings" "this" {
  time_zone = "Asia/Kolkata"
}

resource "boodskap_thing_kind" "pump" {
  name = "Pumps"
  signals = jsonencode([
    { name = "temp", type = "number", unit = "C", label = "Temperature" },
  ])
}

resource "boodskap_thing" "pump" {
  name  = "pump-1"
  label = "Pump in the yard"
  kind  = boodskap_thing_kind.pump.id
  tags  = ["yard"]
}

resource "boodskap_thing_group" "yard" {
  name = "Everything in the yard"
  tags = ["yard"]
}

resource "boodskap_calculated_signal" "fahrenheit" {
  kind    = boodskap_thing_kind.pump.id
  name    = "tempF"
  unit    = "F"
  formula = "round([temp] * 1.8 + 32, 1)"
}

resource "boodskap_zone" "yard" {
  name  = "Yard"
  shape = jsonencode({ type = "circle", center = { lat = 13.08, lon = 80.27 }, radiusM = 150 })
}

resource "boodskap_board" "yard" {
  name = "Yard"
  layout = jsonencode({
    blocks = [
      { id = "temp", kind = "number", thing = boodskap_thing.pump.name, signal = "temp", title = "Pump temperature" },
      { id = "note", kind = "note", text = "Kept as code: change it in the repository." },
    ]
  })
}

resource "boodskap_secret" "chat" {
  name  = "yard-chat"
  kind  = "slack"
  value = var.chat_address
}

resource "boodskap_rule" "too_hot" {
  name = "Pump too hot"
  definition = jsonencode({
    when = [{ kind = "signal", thing = boodskap_thing.pump.name, signal = "temp", op = "over", value = 60 }]
    then = [
      { do = "alert" },
      { do = "slack", secret = boodskap_secret.chat.name, message = "The pump is too hot." },
    ]
  })
}

resource "boodskap_page" "home" {
  name      = "Home"
  path      = "home"
  published = true
  content = jsonencode({
    sections = [{ id = "top", kind = "hero", title = "The yard, live" }]
  })
}

resource "boodskap_api_key" "reader" {
  name   = "Read only"
  scopes = ["things:read", "boards:read"]
}

data "boodskap_signals" "pump" {
  thing = boodskap_thing.pump.name
}

output "thing_token" {
  description = "What the Thing sends with: YOUR_THING_TOKEN."
  value       = boodskap_thing.pump.token
  sensitive   = true
}

output "signals" {
  value = data.boodskap_signals.pump.names
}
