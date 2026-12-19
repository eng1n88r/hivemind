'use strict';
const Desk = (() => {
  const U = 7;
  const OX = 78;
  const OY = 58;
  const P = (x, y, z) => [Math.round((OX + (x - y) * U) * 2) / 2, Math.round((OY + ((x + y) * U) / 2 - z * U) * 2) / 2];
  const pts = (a) => a.map((p) => p.join(',')).join(' ');
  const poly = (a, fill, extra) => `<polygon points="${pts(a)}" fill="${fill}"${extra ? ' ' + extra : ''}/>`;

  function shade(hex, f) {
    const n = parseInt(hex.slice(1), 16);
    const c = [n >> 16, (n >> 8) & 255, n & 255].map((v) => Math.max(0, Math.min(255, Math.round(v * f))));
    return '#' + c.map((v) => v.toString(16).padStart(2, '0')).join('');
  }
  const c3 = (hex) => [shade(hex, 1.14), hex, shade(hex, 0.8)];

  function box(x, y, z, w, d, h, c) {
    return poly([P(x, y + d, z + h), P(x + w, y + d, z + h), P(x + w, y + d, z), P(x, y + d, z)], c[1])
      + poly([P(x + w, y, z + h), P(x + w, y + d, z + h), P(x + w, y + d, z), P(x + w, y, z)], c[2])
      + poly([P(x, y, z + h), P(x + w, y, z + h), P(x + w, y + d, z + h), P(x, y + d, z + h)], c[0]);
  }
  const qY = (y, x0, x1, z0, z1, f, ex) => poly([P(x0, y, z1), P(x1, y, z1), P(x1, y, z0), P(x0, y, z0)], f, ex);
  const qX = (x, y0, y1, z0, z1, f, ex) => poly([P(x, y0, z1), P(x, y1, z1), P(x, y1, z0), P(x, y0, z0)], f, ex);
  const qZ = (z, x0, x1, y0, y1, f, ex) => poly([P(x0, y0, z), P(x1, y0, z), P(x1, y1, z), P(x0, y1, z)], f, ex);
  const g = (cls, body) => `<g class="${cls}">${body}</g>`;

  const SHIRTS = ['#7fc6ff', '#c9a2f2', '#f2b38a', '#f2e08a', '#8fe0c0', '#ff9fb0', '#a8b8ff', '#e8f0f2'];
  const HAIR = ['#5b3a25', '#22262b', '#d9b25f', '#7a3b2a', '#9a9a9a', '#b5562f'];
  const SKIN = ['#e9bd94', '#c98f62', '#f3d2b3', '#8d5a3b'];

  function hash(s) {
    let h = 2166136261;
    for (let i = 0; i < s.length; i++) h = Math.imul(h ^ s.charCodeAt(i), 16777619);
    return h >>> 0;
  }

  function room() {
    let s = '';
    s += box(-0.4, -0.4, -0.4, 10.4, 10.4, 0.4, ['#3a5964', '#2a424b', '#22363e']);
    for (let i = 2; i < 10; i += 2) s += qZ(0.01, i - 0.04, i + 0.04, 0, 10, '#355560') + qZ(0.01, 0, 10, i - 0.04, i + 0.04, '#355560');
    s += qZ(0.02, 2.4, 7.8, 3.5, 8.6, '#4b7482') + qZ(0.03, 2.8, 7.4, 3.9, 8.2, '#55818f');
    s += box(-0.4, -0.4, 0, 0.4, 10.4, 7, ['#8d8672', '#cfc7ae', '#bdb499']);
    s += box(0, -0.4, 0, 10, 0.4, 7, ['#8d8672', '#ddd5bd', '#b0a78d']);
    s += qY(0.01, 0, 10, 0, 0.5, '#9a927b') + qX(0.01, 0, 10, 0, 0.5, '#857d68');
    s += qY(0.01, 4.96, 5.04, 0.5, 7, '#cbc3aa') + qX(0.01, 4.96, 5.04, 0.5, 7, '#aba288');
    s += qY(0.02, 5.9, 9.3, 3.5, 6.4, '#6d6654') + qY(0.03, 6.1, 9.1, 3.7, 6.2, '#8fc1d4') + qY(0.04, 6.1, 9.1, 3.7, 4.3, '#7fb07a');
    s += g('dk-cloud', qY(0.05, 6.4, 7.4, 5.3, 5.6, '#f4f9fb') + qY(0.05, 6.7, 7.7, 5.5, 5.8, '#f4f9fb'));
    s += qY(0.06, 7.55, 7.65, 3.7, 6.2, '#6d6654') + qY(0.06, 6.1, 9.1, 4.9, 5.0, '#6d6654');
    s += box(0.6, 0, 4.9, 4, 0.9, 0.18, c3('#a47b4a'));
    [[0.8, 0.35, 1.1, '#c8503c'], [1.2, 0.3, 0.9, '#3f7fbf'], [1.55, 0.4, 1.2, '#e0b84a'], [2.0, 0.3, 0.8, '#4fa66a'], [2.35, 0.35, 1.0, '#8a5fbf']]
      .forEach(([x, w, h, c]) => { s += box(x, 0.15, 5.08, w, 0.6, h, c3(c)); });
    s += box(3.5, 0.2, 5.08, 0.6, 0.5, 0.4, c3('#b5673f')) + box(3.55, 0.25, 5.48, 0.5, 0.4, 0.5, c3('#5cb878'));
    s += qX(0.02, 4.5, 8.6, 3.1, 6.1, '#8a6238') + qX(0.03, 4.7, 8.4, 3.3, 5.9, '#c69a66');
    s += qX(0.04, 5.0, 5.9, 4.7, 5.6, '#f6e27a') + qX(0.04, 6.2, 7.1, 4.9, 5.6, '#ff9fb0') + qX(0.04, 7.3, 8.1, 4.2, 5.0, '#9fd8ff') + qX(0.04, 5.3, 6.7, 3.6, 4.4, '#f7f4ec');
    s += qX(0.05, 5.5, 6.5, 4.1, 4.18, '#9aa4a8') + qX(0.05, 5.5, 6.2, 3.85, 3.93, '#9aa4a8');
    return s;
  }

  function furniture(state) {
    const lit = state !== 'idle';
    let s = '';
    s += box(0.7, 0.7, 0, 1.1, 2.2, 2.2, c3('#3b4a52')) + qY(2.91, 0.95, 1.55, 1.2, 1.3, '#27343a');
    s += qY(2.91, 1.0, 1.2, 1.7, 1.9, '#6fe3a5', `class="dk-led${lit ? ' on' : ''}"`);
    s += box(0.3, 0.3, 0, 0.3, 2.9, 2.6, c3('#8a6238'));
    s += box(7.2, 0.4, 0, 2.2, 2.7, 2.6, c3('#9d7444'));
    s += qY(3.11, 7.4, 9.2, 1.7, 1.78, '#6e4f2c') + qY(3.11, 7.4, 9.2, 0.85, 0.93, '#6e4f2c') + qY(3.12, 8.1, 8.5, 2.1, 2.2, '#e2dccb') + qY(3.12, 8.1, 8.5, 1.25, 1.35, '#e2dccb');
    s += box(0.2, 0.2, 2.6, 9.4, 3.1, 0.3, c3('#c99b62'));
    s += box(8.2, 0.6, 2.9, 0.9, 0.9, 0.15, c3('#44555e')) + box(8.55, 0.95, 3.05, 0.2, 0.2, 1.7, c3('#5a6d77'));
    s += box(7.5, 0.7, 4.7, 1.6, 0.8, 0.4, c3(lit ? '#f6c35f' : '#7d7150'));
    if (lit) s += poly([P(7.5, 1.5, 4.7), P(9.1, 1.5, 4.7), P(9.6, 3.2, 2.92), P(6.6, 3.2, 2.92)], '#f6c35f', 'class="dk-glow"');
    s += box(4.6, 0.9, 2.9, 0.9, 0.5, 0.7, c3('#8d8672'));
    s += box(3.1, 0.7, 3.5, 3.9, 0.7, 2.7, c3('#e2dccb'));
    const bg = state === 'working' ? '#10262b' : state === 'waiting' ? '#33270d' : '#18252b';
    s += qY(1.41, 3.35, 6.75, 3.8, 5.95, bg);
    if (state === 'working') {
      const cols = ['#6fe3a5', '#7fc6ff', '#6fe3a5', '#f6c35f', '#6fe3a5', '#7fc6ff'];
      const lens = [2.2, 1.4, 2.8, 1.0, 2.4, 1.7];
      lens.forEach((len, i) => { s += qY(1.42, 3.6 + (i % 3 === 1 ? 0.4 : 0), 3.6 + (i % 3 === 1 ? 0.4 : 0) + len, 5.55 - i * 0.3, 5.72 - i * 0.3, cols[i], `class="dk-code c${i}"`); });
    } else if (state === 'waiting') {
      s += g('dk-alert', qY(1.42, 4.85, 5.25, 4.7, 5.7, '#f6c35f') + qY(1.42, 4.85, 5.25, 4.1, 4.45, '#f6c35f'));
    } else {
      s += qY(1.42, 3.6, 3.95, 5.5, 5.7, '#6f8791', 'class="dk-cursor"');
    }
    s += qY(1.42, 6.35, 6.55, 3.6, 3.7, lit ? '#6fe3a5' : '#8a9ea6');
    s += box(1.7, 1.6, 2.9, 0.55, 0.55, 0.6, c3('#f4f1e8')) + qZ(3.51, 1.8, 2.15, 1.7, 2.05, '#6b4a2f');
    if (lit) {
      const [mx, my] = P(1.95, 1.85, 3.7);
      s += `<rect class="dk-steam" x="${mx - 1}" y="${my - 3}" width="1.5" height="3" fill="#e8f0f2"/><rect class="dk-steam b" x="${mx + 1.5}" y="${my - 5}" width="1.5" height="3" fill="#e8f0f2"/>`;
    }
    s += qZ(2.91, 2.3, 3.3, 1.9, 3.0, '#f4f1e8') + qZ(2.92, 2.45, 3.15, 2.1, 2.18, '#9aa4a8') + qZ(2.92, 2.45, 2.95, 2.4, 2.48, '#9aa4a8');
    s += box(3.9, 2.2, 2.9, 2.4, 0.8, 0.12, c3('#d8d2c2')) + qZ(3.03, 4.0, 6.2, 2.3, 2.5, '#b9b3a3') + qZ(3.03, 4.0, 6.2, 2.65, 2.85, '#b9b3a3');
    s += box(6.8, 2.3, 2.9, 0.4, 0.6, 0.15, c3('#e9e4d6'));
    return s;
  }

  function person(state, look) {
    const shirt = c3(look.shirt);
    const skin = c3(look.skin);
    const typing = state === 'working';
    const arm = (x, cls) => g(cls, box(x, 2.9, 2.95, 0.45, 1.9, 0.45, shirt) + box(x, 2.5, 2.98, 0.45, 0.4, 0.35, skin));
    let s = '';
    s += typing ? arm(4.0, 'dk-hand') + arm(5.7, 'dk-hand b') : arm(4.0, '') + arm(5.7, '');
    s += box(4.1, 4.4, 1.7, 0.8, 1.5, 0.5, c3('#3d4f73')) + box(5.2, 4.4, 1.7, 0.8, 1.5, 0.5, c3('#3d4f73'));
    s += box(4.0, 4.6, 1.7, 2.1, 1.2, 2.6, shirt);
    const head = box(4.4, 4.6, 4.3, 1.3, 1.25, 1.3, [shade(look.hair, 1.15), look.hair, look.skin])
      + qX(5.71, 4.6, 5.85, 5.15, 5.6, shade(look.hair, 0.85)) + qX(5.71, 5.25, 5.5, 4.75, 5.0, shade(look.skin, 0.8));
    s += g(typing ? 'dk-head' : '', head);
    if (state === 'waiting') {
      const [bx, by] = P(5.0, 5.2, 6.4);
      s += g('dk-bubble', `<rect x="${bx - 6}" y="${by - 15}" width="12" height="13" fill="#f6c35f"/><rect x="${bx - 2}" y="${by - 2}" width="4" height="3" fill="#f6c35f"/><rect x="${bx - 1}" y="${by - 12.5}" width="2" height="5.5" fill="#33270d"/><rect x="${bx - 1}" y="${by - 5.5}" width="2" height="2" fill="#33270d"/>`);
    }
    return s;
  }

  function chair(dy, withPerson, state, look) {
    let s = box(4.15, 4.45 + dy, 0, 1.9, 1.9, 0.15, c3('#1b2a31')) + box(4.75, 5.05 + dy, 0.15, 0.7, 0.7, 1.15, c3('#22343c'));
    s += box(3.9, 4.2 + dy, 1.3, 2.3, 2.3, 0.4, c3('#3f6170'));
    if (withPerson) s += person(state, look);
    s += box(3.9, 6.2 + dy, 1.7, 2.3, 0.35, 2.2, c3('#4a6b78'));
    return s;
  }

  const FONT = {
    '+': ['...', '.#.', '###', '.#.', '...'], 0: ['###', '#.#', '#.#', '#.#', '###'], 1: ['.#.', '##.', '.#.', '.#.', '###'], 2: ['###', '..#', '###', '#..', '###'],
    3: ['###', '..#', '###', '..#', '###'], 4: ['#.#', '#.#', '###', '..#', '..#'], 5: ['###', '#..', '###', '..#', '###'], 6: ['###', '#..', '###', '#.#', '###'],
    7: ['###', '..#', '..#', '..#', '..#'], 8: ['###', '#.#', '###', '#.#', '###'], 9: ['###', '#.#', '###', '..#', '###'],
  };
  function badge(text) {
    const k = 1.5;
    const w = (text.length * 4 - 1) * k + 2 * k;
    const h = 7 * k;
    const [cx, cy] = P(1.5, 6.3, 3.2);
    const x0 = Math.round(cx - w / 2);
    const y0 = Math.round(cy - h);
    let s = `<rect x="${x0}" y="${y0}" width="${w}" height="${h}" fill="#7fc6ff"/><rect x="${x0 + 3 * k}" y="${y0 + h}" width="${2 * k}" height="${k}" fill="#7fc6ff"/>`;
    [...text].forEach((ch, i) => FONT[ch].forEach((row, y) => [...row].forEach((bit, x) => {
      if (bit === '#') s += `<rect x="${x0 + k + (i * 4 + x) * k}" y="${y0 + k + y * k}" width="${k}" height="${k}" fill="#0e181d"/>`;
    })));
    return g('dk-bubble', s);
  }

  function extras(bots) {
    let s = box(0.7, 8.3, 0, 1, 1, 1.1, c3('#6f7f86')) + qZ(1.11, 0.85, 1.55, 8.45, 9.15, '#3b4a52') + box(1.0, 8.6, 1.0, 0.4, 0.4, 0.25, c3('#f4f1e8'));
    for (let i = 0; i < Math.min(bots, 3); i++) {
      const x = 0.9 + i * 1.5;
      const bot = box(x, 5.4, 0.25, 0.9, 0.9, 0.8, c3('#9fb6bf')) + box(x + 0.1, 5.5, 1.05, 0.7, 0.7, 0.6, c3('#c5d6dc'))
        + qY(6.21, x + 0.2, x + 0.4, 1.25, 1.45, '#f6c35f') + qY(6.21, x + 0.5, x + 0.7, 1.25, 1.45, '#f6c35f') + box(x + 0.4, 5.8, 1.65, 0.1, 0.1, 0.4, c3('#6fe3a5'));
      s += g('dk-bot k' + i, bot);
    }
    if (bots > 3) s += badge('+' + Math.min(bots - 3, 99));
    s += box(8.2, 7.6, 0, 1.2, 1.2, 1.2, c3('#b5673f'));
    s += g('dk-leaf', box(7.9, 7.3, 1.2, 1.8, 1.8, 0.9, c3('#4fa66a')) + box(8.2, 7.6, 2.1, 1.2, 1.2, 0.8, c3('#5cb878')) + box(8.5, 7.9, 2.9, 0.6, 0.6, 0.6, c3('#6fcf8c')));
    return s;
  }

  const cache = new Map();
  function svg(state, seed, bots) {
    const h = hash(seed);
    const key = `${state}|${h % 192}|${bots}`;
    let out = cache.get(key);
    if (!out) {
      const look = { shirt: SHIRTS[h % SHIRTS.length], hair: HAIR[(h >>> 3) % HAIR.length], skin: SKIN[(h >>> 6) % SKIN.length] };
      const present = state !== 'idle';
      out = `<svg viewBox="0 0 156 134" shape-rendering="crispEdges" aria-hidden="true">${room()}${furniture(state)}${chair(present ? 0 : 1.1, present, state, look)}${extras(bots)}</svg>`;
      cache.set(key, out);
    }
    return { key, svg: out, delay: h % 10 };
  }

  function html(session, size) {
    const bots = session.agents ? session.agents.running.length : 0;
    const d = svg(session.status, session.id, bots);
    return `<span class="desk ${size} d${d.delay}" data-static="${d.key}|${size}">${d.svg}</span>`;
  }

  return { html };
})();
