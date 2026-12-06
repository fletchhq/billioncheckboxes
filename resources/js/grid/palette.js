// Bloom's canvas tokens for the renderers; the CSS custom properties in
// app.css carry the same values for the HUD.
const hex = (h) => [1, 3, 5].map((i) => parseInt(h.slice(i, i + 2), 16) / 255);

const make = (t) => Object.fromEntries(Object.entries(t).map(([k, v]) => [k, typeof v === "string" ? hex(v) : v]));

export const PALETTES = {
  light: make({
    canvas: "#FBFAF7", mat: "#F3F1EB", rule: "#DED9CB", grid: "#EFECE4", box: "#FFFFFF", edge: "#CBC6B6",
    edgeHover: "#8C8574", boxHover: "#FFFFFF", ink: "#14161B", mark: "#FBFAF7", press: "#EFEBE0",
    amber: "#E6972A", amberText: "#8A5300", frame: "#CBC6B6", ringA: 0.3, haloA: 0.13, rippleA: 0.38, dark: 0,
  }),
  dark: make({
    canvas: "#0C0E12", mat: "#111419", rule: "#242933", grid: "#1A1E25", box: "#15181E", edge: "#39404D",
    edgeHover: "#5A6472", boxHover: "#1A1E25", ink: "#E9EAEE", mark: "#0C0E12", press: "#22262F",
    amber: "#E6972A", amberText: "#F5B544", frame: "#39404D", ringA: 0.26, haloA: 0.2, rippleA: 0.46, dark: 1,
  }),
};

export const css = (c, a = 1) => `rgba(${c.map((v) => Math.round(v * 255)).join(",")},${a})`;
