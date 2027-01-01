# Configuration Use-Cases

Use these checks when loading compensation plans for Go or the Rust worker.

## Table of Contents

- [UC-CFG-001: Validate a plan before loading the worker](#uc-cfg-001-validate-a-plan-before-loading-the-worker)
- [UC-CFG-002: Show where an unknown plan key occurs](#uc-cfg-002-show-where-an-unknown-plan-key-occurs)
- [UC-CFG-003: Check amounts against currency precision](#uc-cfg-003-check-amounts-against-currency-precision)
- [UC-CFG-004: Identify the exact plan loaded for a run](#uc-cfg-004-identify-the-exact-plan-loaded-for-a-run)

---

### UC-CFG-001: Validate a plan before loading the worker

**Added:** Unreleased
**Files:** `internal/config/embedded_schema.go`, `internal/config/pipeline.go`, `internal/config/translate.go`

**Problem:** A command needs to reject invalid YAML plans and still show warnings for plans it can load.

**Solution:** `NewEmbeddedPipeline` loads the schema shipped with the binary. `Pipeline.LoadAndValidate` runs schema and business checks and translates accepted plans to worker JSON.

**Usage:**
```go
pipeline, err := config.NewEmbeddedPipeline()
if err != nil {
	return err
}
payload, findings, err := pipeline.LoadAndValidate(source)
if err != nil {
	return err
}
report(findings)
if payload == nil {
	return errors.New("plan failed validation")
}
return client.LoadPlan(ctx, payload)
```

**Notes:** A nil error alone does not mean the plan passed. Use `Pipeline.Load` when the caller needs the typed Go plan only.

---

### UC-CFG-002: Show where an unknown plan key occurs

**Added:** Unreleased
**Files:** `internal/config/schema.go`, `internal/config/schema_keys.go`, `internal/config/errors.go`

**Problem:** The same misspelled key can appear in several nested objects, and a schema error can omit the containing object.

**Solution:** Display the findings from `Pipeline.Load`. During schema validation, `keyFindings` walks the schema and document together to locate each occurrence and collapse duplicate reports at the same site.

**Usage:**
```go
_, findings, err := pipeline.Load(source)
if err != nil {
	return err
}
for _, finding := range findings {
	if finding.Path == "" {
		showPlanError(finding.Message)
		continue
	}
	showFieldError(finding.Path, finding.Message)
}
```

**Notes:** Keep findings separate even when their messages match. A location can identify the containing object. If the walk cannot place a key, leave the finding at plan level.

---

### UC-CFG-003: Check amounts against currency precision

**Added:** Unreleased
**Files:** `internal/config/rules_money.go`, `internal/currency/currency.go`, `internal/currency/minor_units.csv`, `engine/network-engine/src/currency.rs`

**Problem:** A fixed two-decimal check can accept fractional units in one currency and reject valid prices in another.

**Solution:** Run the plan through `Pipeline.Load`. The business rules use `currency.MinorUnits` to check monetary amounts against the base currency. Go and Rust read the same currency table.

**Usage:**
```go
// In the plan editor, alongside the full validation report:
for _, finding := range findings {
	switch finding.Code {
	case "unknown_currency":
		promptForCurrency()
	case "not_whole_minor_units":
		highlightAmount(finding.Path)
	}
}
```

**Notes:** An unknown currency has no precision to check. Correct the currency and validate again before accepting amounts. Rounding during import would change the plan.

---

### UC-CFG-004: Identify the exact plan loaded for a run

**Added:** Unreleased
**Files:** `internal/networkengine/plan_hash.go`, `internal/config/pipeline.go`, `internal/networkengine/engine_client.go`

**Problem:** A replay needs to tell whether the worker received the same plan as the original run.

**Solution:** Pass the accepted JSON from `Pipeline.LoadAndValidate` directly to `networkengine.PlanHash` and `EngineClient.LoadPlan`. Keep the returned identifier with the run.

**Usage:**
```go
hash, err := networkengine.PlanHash(payload)
if err != nil {
	return err
}
if hash != expectedHash {
	return errors.New("plan differs from the saved run")
}
return client.LoadPlan(ctx, payload)
```

**Notes:** The hash covers exact bytes. Reformatting JSON or changing field order can change the identifier even when the source YAML is unchanged. See [UC-NET-015](network-engine.md#uc-net-015-immutable-run-registry-with-a-visibility-flip-results-store) for run storage.
