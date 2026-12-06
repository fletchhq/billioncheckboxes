// resolveTile returns LOD k tile (tx, ty) from the cache, or the nearest
// coarser cached tile that covers it, so zooming refines like a map.
export function resolveTile(cache, k, tx, ty) {
  for (let e = k; e <= 9; e++) {
    const t = cache.peek(e, tx >> (e - k), ty >> (e - k));
    if (t) return t;
  }
  return null;
}

// FX kinds: an amber ripple, a remote toggle's flash, and a spark.
export const RIPPLE = 0;
export const REMOTE = 1;
export const SPARK = 2;
export const FX_LIFE = [660, 420, 1400];
