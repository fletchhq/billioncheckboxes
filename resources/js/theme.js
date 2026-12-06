// Runs before the first paint so a saved theme never flashes the other one.
try {
  const t = localStorage.getItem("obc.theme");
  if (t === "light" || t === "dark") document.documentElement.dataset.theme = t;
} catch {}
