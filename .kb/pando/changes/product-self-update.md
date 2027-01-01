# A composed product is not updated from Pando's releases

Date: 2027-01-01. Branch `alchemai-team/product-self-update`, pending owner review.

`pando update` and the "update available" notices always looked at Pando's own releases, also in a binary that
registers another identity with `pkg/product`. Updating replaced that product with plain Pando.

- `pkg/product`: `Identity.UpdateMessage`, the text that tells users how the product is updated, and
  `UpdateMessage()`, empty for plain Pando.
- `internal/updatecheck`: `Disabled()`; both lookups refuse before any request and `/api/v1/version` reports
  `checkable: false`, so the WebUI and the desktop app show no update.
- `cmd/update.go`: the command returns the product's message; the start-up notice stays silent.

Any registered identity turns it off, with or without a message. A product that registers none behaves as Pando.

Tests: `internal/updatecheck/product_test.go`, `cmd/update_product_test.go`.
