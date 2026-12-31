# Frontend integration — MES / CMMS + Production

## Services

| UI domain | Service | Gateway base |
|-----------|---------|--------------|
| CMMS, assets, telemetry, KPIs, alerts | **iag-mes** | `http://localhost:8080/api/v1/mes/api/v1` |
| Production runs, orders, schedule, shifts | **iag-production** | `http://localhost:8080/api/v1/production/api/v1` |

All requests require `Authorization: Bearer <JWT>` except `/health` and `/ready`.

## Production pane (inspire-cmms-v6)

| UI pane | Primary endpoints (`iag-production`) |
|---------|-------------------------------------|
| Production runs | `GET /production-runs`, `POST /production-runs`, `POST .../:id/advance`, `POST .../:id/complete` |
| Production schedule | `GET /production-orders/schedule`, `GET /schedule-blocks` |
| Shifts | `GET /shift-logs`, `POST /shift-logs`, `GET /operators` |

Production run complete (warehouse + QC):

```json
POST /production-runs/{id}/complete
{
  "kg_out": 980,
  "moisture": 11.2,
  "submit_qc_sample": true,
  "warehouse_output": {
    "batch_business_id": "BAT-2026-035",
    "item_id": "uuid-from-warehouse",
    "qty": 980,
    "bin_code": "STG-01",
    "lot_key": "BAT-2026-035",
    "qc_hold": true
  }
}
```

## CMMS pane (`iag-mes`)

| UI pane | Primary endpoints |
|---------|-------------------|
| Plants & sites | `GET /plants`, `GET /plants/:code`, `GET /sections?plant=` |
| Lines | `GET /lines?plant=`, `GET /lines/:code`; `POST /lines` and `PUT /lines/:code` take the whole line: `{name, kind, status, plant_code, section_code, version, steps: [{name, takes_part, is_storage, counts_output, own_products, machines: [tag], feeds: [line code]}]}`. A `PUT` whose `version` is old is refused (409). `GET /lines` also gives `removed: [{code, name, plant_code}]`, the lines that are gone, so records that quote one can still name it. A machine is on one line at most; the last step counts output unless another is marked. Changing takes `mes.change_asset` |
| Machine types | `GET /machine-types`; `POST /machine-types` `{name}`; `PATCH /machine-types/:name` `{name, active}`. A rename changes the machines and maintenance templates of that type. Changing takes `mes.change_asset` |
| Asset registry | `GET /assets`, `GET /assets/:tag`, `PATCH /assets/:tag` |
| Registering a machine | `GET /assets/finance-options` lists Finance's assets not yet registered (no cost); `POST /assets` with `finance_asset_ref` takes the tag from the asset. Required when `MACHINES_REQUIRE_FINANCE_ASSET=true` |
| Linking a registered machine to its asset | `GET /assets/finance-options?for=<tag>` lists what it can be; `POST /assets/:tag/finance-claim` `{asset_ref}` suggests one, `DELETE` takes it back. `finance_claim` on the machine shows a suggestion waiting or refused. Finance answers with `GET /finance-claims`, `POST /finance-claims/:id/confirm` and `/refuse` `{reason}` (`finance.run_depreciation` or `finance.change_ledger`). The tag never changes |
| Machines to install | `GET /assets/from-stores` lists machines Stores handed to an installing department; registering one with `POST /assets` takes it off the list; `POST /assets/from-stores/:tag/dismiss` `{reason}` takes off something that is not a machine |
| Installing departments | `GET /settings/install-departments` → `{departments, source, updated_by, updated_at, options}` (`options` = Stores' list, null when Stores could not be read); `PUT` `{departments: [codes]}`, empty turns the step off. Until it is saved, `MACHINES_FROM_STORES_DEPARTMENTS` applies |
| Work orders | `GET /work-orders`, `POST /work-orders`, `POST /work-orders/:num/complete` |
| Downtime | `GET /downtime-events`, `POST /downtime-events` |
| Maintenance / PM | `GET /pm-templates`, `GET /pm-schedules`, `GET /maintenance/calendar` |
| Live telemetry | `GET /assets/:tag/telemetry`, `POST /telemetry/ingest` (JWT/EAV) |
| Machine IoT devices | `GET/POST /iot/devices`, `GET /iot/ingestion` — device keys for edge ingest |
| Machine IoT ingest (devices) | Gateway `POST /api/v1/mes/api/iot/readings` → private `machine-telemetry` (not the MES process) |
| Machine hypertable / OEE | `GET /assets/:tag/machine-readings[/latest]`, `GET /assets/:tag/machine-oee` (`mes.view_telemetry`) |
| KPIs / alerts | `GET /kpis/snapshots`, `GET /alerts` |

## Permissions

- Production: `production.view_*`, `production.add_run`, … + gateway `platform.access_production`
- MES/CMMS: `mes.view_*`, … + gateway `platform.access_mes`
