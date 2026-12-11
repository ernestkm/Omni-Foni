# RICA verification and mobile inventory

South African operators must verify a subscriber's identity (RICA) before
activating a SIM. This surface records the verification and fails closed on
activation when it is missing or stale.

## RICA verifications (`services/identity`)

`POST /rica-verifications` records a pending check for a `party_id` in a
tenant (admins may target any tenant, resellers are pinned to their own, plain
users are 403). It requires `Idempotency-Key`; an identical replay returns
`200` with the same record and a changed payload returns `409`.

The ID/passport number is **never stored or returned**: the row keeps a masked
value (`****1234`) and a peppered SHA-256 digest (`IDENTITY_RICA_HASH_KEY`).
`document_type` is `sa_id` (13 digits) or `passport` (5-20 alphanumerics).

`PATCH /rica-verifications/{id}` advances the state:

```
pending  -> verified | rejected | expired
verified -> expired
```

`rejected` and `expired` are terminal. Moving to `verified` requires a
`verified` proof of address, stamps `verified_at`, and sets `expires_at`
(default one year, or an explicit future value). `GET /rica-verifications`
filters by `tenant_id`, `party_id` and `status`; `GET /rica-verifications/{id}`
and `.../events` expose the record and its append-only transition log. Each
row carries `retention_class`; records follow the identity class and are
cascaded away at account closure.

## Mobile resources (`services/catalogue`)

`mobile_resources` shares its primary key with the SID `resources` row, so
orders and `service_resources` keep referencing the generic resource id.
`POST /mobile-resources` registers one of:

| `resource_kind` | required identifiers |
| --- | --- |
| `sim_card` | `iccid` (18-22 digits), `imsi` (14-16) |
| `esim_profile` | `eid` (32 digits) |
| `msisdn` | `msisdn` (5-15) |

Optional identifiers are validated when present; ICCID, IMSI, MSISDN and EID
are each unique across inventory. `mno_code`, `port_in_status` (MNP) and
`lifecycle_state` are tracked, with the detailed lifecycle in
`mobile_resources` and a SID summary mirrored onto `resources.state`:

```
available -> reserved -> rica_pending -> active -> suspended
     any non-terminal -> retired (terminal)
```

`PATCH /mobile-resources/{id}` changes only `lifecycle_state` and
`port_in_status`; every transition is appended to `mobile_resource_events`
together with the acting operator.

## Activation gate

A customer order that requests any mobile resource must carry
`customer_party_id` and, at acceptance, an unexpired verified RICA record for
that party (checked through identity with the caller's bearer). The order stores
`rica_verification_id` and `rica_expires_at`; provisioning re-checks the
snapshot and fails closed with `rica_unverified` when it is missing or expired.
A successful activation moves the mobile resource to `active` and links it to
the service.
