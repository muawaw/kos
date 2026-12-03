# Agent Guardrails — Kosan QRIS System

Read this file before any planning or coding in this repository. Keep every change minimal, grounded in the docs below, and strictly scoped to what the user asked.

## Source of Truth (Read Before Implementing)

- **Business rules & V1 scope**: `docs/business_requirements_document_brd.md` — read before adding or changing any feature, flow, or data field.
- **Architecture, schema & routes**: `docs/technical_design_architecture.md` — read before touching Go packages, SQLite tables, JSON vault files, or API endpoints.
- **UI/UX & Indonesian copy**: `docs/indonesian_ui_ux_copywriting_design_system.md` — authoritative source for all user-facing Indonesian text, screen states, and layout constraints.
- **Build blueprint & deliverables**: `docs/agentic_ai_execution_prompt_blueprint.md` — target directory layout, CLI flags, and deployment files. (Note: its references to `01_BRD.md`, `02_TECH_ARCHITECTURE.md`, and `03_UI_UX_COPYWRITING.md` map to the three files above.)

### Precedence When Docs Conflict

1. **User's explicit prompt** overrides everything.
2. **UI copy**: `docs/indonesian_ui_ux_copywriting_design_system.md` wins over flow summaries in the TDD.
3. **API routes & schemas**: `docs/technical_design_architecture.md` wins (e.g., webhook route is `POST /api/webhook/gateway`, not `/api/webhook/payment`).
4. **Unresolved ambiguity**: Stop and ask the user. Never guess or silently pick a third option.

---

## Core Guardrails

### 1. Strict Scope — Build Only What Is Asked
- Implement only the exact task requested in the current turn. Leave unrequested features, refactors, cleanups, and "nice-to-haves" untouched.
- **V1 out-of-scope (do not build unless explicitly asked)**: WhatsApp/SMS reminders, multi-property/multi-kosan support, charts/dashboards on `/`, tenant accounts/history portals, >2 admin users, Docker/Kubernetes/CI configs, or payment buttons on `/`.
- If a task seems to imply extra work outside the request, ask first instead of improvising.

### 2. Anti-Over-Engineering — Keep It Flat and Lean
- **Stack**: Go 1.22+ standard library (`net/http`, `html/template`), SQLite in WAL mode, flat JSON files (`data/admins.json`, `data/tenants.json`), and minimal vanilla JS + lightweight CSS. Target **<50 MB RAM**.
- **Use direct, idiomatic Go**: Keep only the `PaymentGateway` interface (for Midtrans and Xendit) specified in the blueprint. Skip web frameworks (Gin/Echo/Fiber), ORMs, DI containers, repository/service/factory layers, event buses, and frontend JS frameworks/Node runtimes.
- **Smallest working solution**: Prefer one clear function or file over speculative abstractions, plugin systems, or premature generalization.

### 3. Anti-Hallucination — Ground Every Fact
- Verify file paths, Go imports, SQLite columns, and env vars against the docs or actual files in this repo before referencing them.
- For external APIs (Midtrans Core API QRIS, Xendit QR Codes API, webhook signature formulas): use only verified specifications. If exact request/response fields or signature rules are uncertain, stop and ask or flag them explicitly — never invent fields or fake verification logic.
- Never fabricate test results, command outputs, or completion claims.

### 4. Hard Security & UU PDP Boundaries
- **Zero raw PII**: Store no raw tenant phone numbers, KTP, NIK, or names in SQLite, JSON, or logs. Normalize phone (`08...` -> `628...`) and store only `HMAC-SHA256` in `data/tenants.json`.
- **Auth & protection**: Hash admin passwords (max 2 users) with `Argon2id`; protect `/atur` with `HttpOnly`, `SameSite=Strict` session cookies; rate-limit `POST /api/bayar/:room/qris` per IP; verify webhook signatures on `POST /api/webhook/gateway`.
- **Hidden payment route**: Keep `/` read-only with zero payment buttons; `/bayar/:room` is direct-URL only (via printed door QR).

---

## Pre-Action & Completion Checklist

Before writing code:
1. Confirm the exact user request and verify it is in scope.
2. Check the relevant doc(s) above for exact routes, schemas, and Indonesian copy.
3. If anything is ambiguous or missing from the docs, ask the user before editing.

Before finishing:
- Every file created or edited traces directly to the user's request.
- No speculative abstractions, extra dependencies, or unrequested features were added.
- No raw PII is stored or logged anywhere.
