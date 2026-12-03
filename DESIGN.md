# Design Direction — Kosan QRIS Management

Surface mode: **Operate** (fast, scannable daily utility for kosan PIC, owner, and tenants on budget Android phones over 4G).

## Dials
- **ENERGY: 1** (Calm, clear operational tool; urgency appears only on unpaid rooms).
- **RHYTHM: 1** (Predictable room-card grid so PIC can scan 16–30 rooms in under 3 seconds).
- **MOTION: 1** (Tactile hover/active states only; zero decorative animations or endless loops; respects `prefers-reduced-motion`).

## Palette (WCAG AA Verified)
- **Ground**: `#F8F6F1` (warm paper neutral — softer than sterile `#FFFFFF` under bright indoor/outdoor light).
- **Surface**: `#FFFFFF` (crisp cards and QR container with generous quiet zone).
- **Border**: `#D8D2C7` (warm stone hairline).
- **Ink**: `#1C1917` (primary text), `#57534E` (secondary text).
- **Primary Accent**: `#0F766E` / hover `#115E59` (deep Nusantara teal — distinct from red unpaid and green paid states; used only on primary CTAs, active tabs, and focus rings).
- **Status Semantic Colors** (always paired with bold Indonesian label and icon, never color alone):
  - **Belum Bayar (Unpaid)**: text `#B91C1C`, tint `#FEF2F2`, border `#DC2626`.
  - **Lunas (Paid)**: text `#15803D`, tint `#F0FDF4`, border `#16A34A`.
  - **Kosong (Vacant)**: text `#44403C`, tint `#F5F5F4`, border `#A8A29E`.

## Typography & Layout
- **Font**: System humanist sans (`system-ui, -apple-system, "Segoe UI", Roboto, sans-serif`) for zero render-blocking network requests on 4G. `font-variant-numeric: tabular-nums` on Rupiah amounts and room numbers.
- **Scale**: Fluid `clamp()` headings; minimum 14px body text; 44px minimum tap targets (52px primary CTA on `/bayar/:room`).
- **Breakpoints**: Mobile-first single column (<480px), 2 columns (480px+), 3 columns (720px+), 4 columns (1024px+).
- **Radii**: `10px` cards, `8px` inputs/buttons, `6px` status badges (never all-pill).
- **Shadows**: Flat cards with crisp borders; subtle shadow only on open modal sheets to mark elevation.
