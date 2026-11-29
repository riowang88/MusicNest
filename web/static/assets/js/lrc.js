// LRC parsing → [{ time_ms, text, translation }], sorted.

const TAG = /\[(\d{1,3}):(\d{1,2})(?:[.:](\d{1,3}))?\]/g;

export function parseLRC(text) {
  const map = new Map();
  for (const raw of String(text || '').split(/\r?\n/)) {
    TAG.lastIndex = 0;
    const times = [];
    let m;
    let last = 0;
    while ((m = TAG.exec(raw))) {
      const frac = m[3] ? Number(m[3].padEnd(3, '0').slice(0, 3)) : 0;
      times.push(Number(m[1]) * 60000 + Number(m[2]) * 1000 + frac);
      last = TAG.lastIndex;
    }
    if (!times.length) continue;
    const body = raw.slice(last).trim();
    for (const t of times) {
      // Same timestamp twice = original + translation (common LRC convention).
      if (map.has(t)) {
        const prev = map.get(t);
        if (body && !prev.translation && body !== prev.text) prev.translation = body;
      } else {
        map.set(t, { time_ms: t, text: body, translation: '' });
      }
    }
  }
  return [...map.values()].filter((l) => l.text || l.translation).sort((a, b) => a.time_ms - b.time_ms);
}

/** Accepts either the JSON shape ({lines:[...]}) or raw LRC text. */
export function normalizeLyrics(data) {
  if (!data) return [];
  if (typeof data === 'string') return parseLRC(data);
  if (Array.isArray(data.lines)) {
    return data.lines
      .map((l) => ({ time_ms: Number(l.time_ms) || 0, text: l.text || '', translation: l.translation || '' }))
      .filter((l) => l.text || l.translation)
      .sort((a, b) => a.time_ms - b.time_ms);
  }
  if (typeof data.lrc === 'string') return parseLRC(data.lrc);
  return [];
}

export function lineIndexAt(lines, ms) {
  let lo = 0, hi = lines.length - 1, ans = -1;
  while (lo <= hi) {
    const mid = (lo + hi) >> 1;
    if (lines[mid].time_ms <= ms) { ans = mid; lo = mid + 1; } else hi = mid - 1;
  }
  return ans;
}
