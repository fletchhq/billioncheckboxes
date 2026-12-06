# Design drops (M3 client)

Rejected options from the M3 build, one line each.

- HUD as four corner widgets (top-left counter, top-right telemetry, bottom-left minimap, bottom dock): dropped for Bloom's "one pane" (frames 01, 02, 04 §06), which holds the counter and every control; the telemetry pill and minimap stay as separate overlays because the brief requires them and Bloom's pane has no slot for them.
- Ripple on your own toggles: dropped; Bloom's sheet says "ink is you, amber is everyone else", so amber rings and ripples mark other people's changes only.
- Toggling at every zoom: dropped; below 6 px a box a tap zooms toward it, since a 2 px box cannot be aimed at.
- "$5 VPS" and "154 MB" in the hero build line: dropped as unverified numbers; the line shows the server's live memory and "one VPS".
- Fonts in public/fonts: moved to resources/fonts so the asset pipeline fingerprints them and rewrites the CSS url()s.
- Theme bootstrap as an inline nonce'd script: replaced by a blocking same-origin js/theme.js, which needs no nonce plumbing in the layout.
