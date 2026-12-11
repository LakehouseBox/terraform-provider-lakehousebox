---
page_title: "lakehousebox_agent Resource"
description: |-
  A hosted agent: its prompt, model, grants, triggers, memory and limits.
---

# lakehousebox_agent

A hosted agent: a prompt LakehouseBox runs next to the data, on a schedule, when a table it watches changes, or on
demand. The whole definition is declared here, so an agent is reviewed and changed like the rest of the setup.

```terraform
resource "lakehousebox_agent" "photo_inspector" {
  name           = "photo_inspector"
  prompt         = file("agents/photo_inspector.md")
  model          = "claude-opus-5-5"
  read           = ["city"]
  write          = ["city.photos.analysed"]
  on_commit      = ["city.photos.uploaded"]
  notify_owner   = true
  artifacts      = false
  max_tool_calls = 40
  template       = "intake"
}

resource "lakehousebox_agent" "weekly_report" {
  name          = "weekly_report"
  prompt        = file("agents/weekly_report.md")
  read          = ["city"]
  schedule      = "0 8 * * 1"
  timezone      = "Europe/Madrid"
  memory_topics = ["hotspots"]
  artifacts     = true
}
```

- `prompt` is required: what the agent does. Leading and trailing white space carry no meaning (a file's final newline
  plans no change).
- `read`: the catalogs it reads; its grants become exactly these. `write`: the tables it may append rows to.
- What starts it: `schedule` (five cron fields, at most hourly, in `timezone`), `on_commit` (tables whose new snapshots
  start it, at most hourly) with an optional `on_commit_if` (a read-only SQL whose first column must be true), or
  neither (it runs on demand).
- `memory_topics`, `state_keys`, `notify_owner`, `artifacts`, `run_seconds`, `max_tool_calls`, `template`, `paused`,
  `allow_hosts`: as `lhbox agent create` names them.
- An attribute left out is the agent's own: kept as it is and never sent. An empty value clears it (`schedule = ""`,
  `on_commit = []`, `memory_topics = []`).
- Every change carries the version the plan read: if someone changed the agent meanwhile (on the account page, with
  `lhbox agent update`, or in a talk with it), the apply stops with `version_conflict` instead of overwriting it.
  The catalogs it reads are checked the same way: a change of `read` is applied only over the catalogs the plan read.
- `org`: the organisation's id or its handle, when the key's person is in several. Another organisation replaces the
  agent; the same one by its id or its handle does not.
- A person's integrations and web keys are attached by that person, not here. A change of `allow_hosts` keeps the web
  keys of the hosts that stay; the API takes that change only from the person who attached them (their own key), and
  refuses it from anyone else instead of dropping a key.
- Destroying the resource stops the agent for good; its runs stay readable as history.

## Import

```shell
tofu import lakehousebox_agent.photo_inspector photo_inspector
```
