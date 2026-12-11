---
page_title: "lakehousebox_context_file Resource"
description: |-
  One file of a catalog's or the organisation's context: metric definitions, notes, query recipes, conventions.
---

# lakehousebox_context_file

One text file of a context repository: a catalog's (notes, query recipes, and `metrics.yaml`, its metric definitions,
which hosted agents read and never change) or the organisation's (definitions and conventions across its catalogs,
written by its admins). Every change of the text is a recorded change with `message` as its reason, in the history the
account page shows, with its diff and Undo.

```terraform
resource "lakehousebox_context_file" "metrics" {
  catalog = "city"
  path    = "metrics.yaml"
  text    = file("context/city/metrics.yaml")
  message = "Metric definitions, from the repository"
}

resource "lakehousebox_context_file" "conventions" {
  org  = "acme"
  path = "conventions.md"
  text = file("context/conventions.md")
}
```

- Set `catalog` or `org`, not both. `AGENTS.md` is `lakehousebox_catalog_agents_md`.
- A create never replaces a file that already exists: import it. An update writes only over the version the plan read:
  a file changed meanwhile stops the apply with `context_changed`.
- A new `message` alone changes nothing; it is recorded with the next change of the text.
- UTF-8 text, at most 256 KB a file. A person's own context is theirs and their analyst's, and not managed here.
- Destroying it removes the file; its history stays. A destroy also removes only the version the plan read: a file
  changed meanwhile stays, and the apply stops with `context_changed`.

## Import

```shell
tofu import lakehousebox_context_file.metrics 'city|metrics.yaml'
tofu import lakehousebox_context_file.conventions 'org:acme|conventions.md'
```
