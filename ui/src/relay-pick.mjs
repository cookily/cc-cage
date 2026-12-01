import { detectNodeRegion } from "./proxy-region.mjs";

// detectNodeRegion answers "ZZ" when a name shows no region.
const regionOf = (name) => {
  const code = detectNodeRegion(name);
  return code === "ZZ" ? "" : code;
};

// The region of an exit: the one its panel declares (Ferry's ISO code), else
// the one its name shows (flag, place name, airport code).
export function exitRegion(exit) {
  return exit?.region || regionOf(exit?.name);
}

// Where a region's nodes usually are (latitude, longitude of the city most
// airports and panels put them in), for "the nearest region" when none of a
// relay subscription's nodes is in the exit's own.
const REGION_POINTS = {
  HK: [22.3, 114.2], MO: [22.2, 113.5], TW: [25.0, 121.5], CN: [31.2, 121.5], JP: [35.7, 139.7], KR: [37.6, 127.0],
  SG: [1.35, 103.8], MY: [3.1, 101.7], TH: [13.7, 100.5], VN: [10.8, 106.7], PH: [14.6, 121.0], ID: [-6.2, 106.8],
  KH: [11.6, 104.9], MN: [47.9, 106.9], IN: [19.1, 72.9], PK: [24.9, 67.0], BD: [23.8, 90.4], KZ: [43.2, 76.9],
  AU: [-33.9, 151.2], NZ: [-36.8, 174.8],
  US: [37.4, -121.9], CA: [43.7, -79.4], MX: [19.4, -99.1], BR: [-23.5, -46.6], AR: [-34.6, -58.4], CL: [-33.4, -70.6],
  GB: [51.5, -0.1], IE: [53.3, -6.3], FR: [48.9, 2.4], DE: [50.1, 8.7], NL: [52.4, 4.9], BE: [50.8, 4.4],
  CH: [47.4, 8.5], IT: [45.5, 9.2], ES: [40.4, -3.7], PT: [38.7, -9.1], AT: [48.2, 16.4], SE: [59.3, 18.1],
  NO: [59.9, 10.8], FI: [60.2, 24.9], DK: [55.7, 12.6], PL: [52.2, 21.0], CZ: [50.1, 14.4], UA: [50.5, 30.5],
  RU: [55.8, 37.6], TR: [41.0, 29.0], AE: [25.2, 55.3], SA: [24.7, 46.7], IL: [32.1, 34.8],
  ZA: [-26.2, 28.0], EG: [30.0, 31.2], NG: [6.5, 3.4], KE: [-1.3, 36.8],
};

// regionDistance is the great-circle distance in km between two regions'
// usual node cities; Infinity when either is not known.
export function regionDistance(a, b) {
  const p = REGION_POINTS[a];
  const q = REGION_POINTS[b];
  if (!p || !q) return a && a === b ? 0 : Infinity;
  const rad = Math.PI / 180;
  const dLat = (q[0] - p[0]) * rad;
  const dLon = (q[1] - p[1]) * rad;
  const h = Math.sin(dLat / 2) ** 2 + Math.cos(p[0] * rad) * Math.cos(q[0] * rad) * Math.sin(dLon / 2) ** 2;
  return 2 * 6371 * Math.asin(Math.sqrt(h));
}

// nearestFirst orders nodes for a test that may end before all of them are
// measured: the ones in an exit's region, then the nearest region's, taking
// turns between the exits' regions. The order is kept otherwise.
export function nearestFirst(regions, nodes) {
  const lists = [...new Set((regions || []).filter(Boolean))].map((region) => nodes
    .map((node, i) => ({ node, i, far: regionDistance(region, regionOf(node.name)) }))
    .sort((a, b) => (a.far === b.far ? a.i - b.i : a.far < b.far ? -1 : 1)));
  if (!lists.length) return [...nodes];
  const ordered = new Set();
  for (let i = 0; i < nodes.length; i++) for (const list of lists) ordered.add(list[i].node);
  return [...ordered];
}

// The relay in front of an exit: the fastest working candidate in the exit's
// region (sameRegion). Without one, the nearest region's fastest working
// candidate (2026-11-30: the fastest from this computer anywhere ignored the
// way on from the relay to the exit); candidates of no known region come
// last, by speed. avoidRegions are tried after the others: picks for one
// exit then spread over regions. region is the relay's own.
// results are POST /api/proxy/delay's: [{ node_id, delay } | { node_id, error }].
export function pickRelay({ region, candidates, results, exclude = [], avoidRegions = [] }) {
  const delays = new Map();
  for (const result of results || []) {
    if (!result?.error && Number.isFinite(result?.delay) && result.delay > 0) delays.set(result.node_id, result.delay);
  }
  const working = (candidates || []).filter((node) => delays.has(node.id) && !exclude.includes(node.id));
  const fastest = (list) => list.reduce((best, node) => (!best || delays.get(node.id) < delays.get(best.id) ? node : best), null);
  const same = region ? fastest(working.filter((node) => regionOf(node.name) === region)) : null;
  let node = same;
  if (!node) {
    const fresh = working.filter((n) => !avoidRegions.includes(regionOf(n.name)));
    const pool = fresh.length ? fresh : working;
    // Nearest region first, the fastest within it; no region known, the fastest.
    node = pool.reduce((best, n) => {
      if (!best) return n;
      const d = region ? regionDistance(region, regionOf(n.name)) : 0;
      const e = region ? regionDistance(region, regionOf(best.name)) : 0;
      return d < e || d === e && delays.get(n.id) < delays.get(best.id) ? n : best;
    }, null);
  }
  return node ? { node, delay: delays.get(node.id), sameRegion: Boolean(same), region: regionOf(node.name) } : null;
}
