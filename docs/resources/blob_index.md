---
page_title: "lakehousebox_blob_index Resource"
description: |-
  A blob index rule: each file uploaded under a prefix becomes one row of a table.
---

# lakehousebox_blob_index

Each file uploaded under `prefix` of the catalog's file bucket becomes one row of `table`, its columns read by
`extractors`: `basic` (key, size, type, dates), `image` (width, height, EXIF date), `filename_time`, `path_parts`,
`constant`. The table must exist (a migration makes it).

```terraform
resource "lakehousebox_blob_index" "photos" {
  catalog      = "city"
  name         = "photos"
  prefix       = "photos/uploaded/"
  table        = "photos.uploaded"
  extractors   = jsonencode(["basic", "image"])
  poll_seconds = 30
}
```

- A rule is changed only by making a new one: every attribute but `roll_seconds` and `inactivity_seconds` replaces it.
  Those two are sent when the rule is made and never read back.
- Destroying it stops the indexing: the table, its rows and the files stay.

## Import

```shell
tofu import lakehousebox_blob_index.photos 'city|photos'
```

The rule is looked up in that catalog only, by its name or id: a rule of the same name in another catalog is never
imported in its place.
