'use strict';
const Sprite = (() => {
  const PAL = {
    y: '#f6c35f', k: '#33270d', w: '#7fc6ff', a: '#9fb6bf', g: '#6fe3a5', b: '#7fc6ff', r: '#ff9a8a',
    f: '#c5d6dc', s: '#0e181d', m: '#9fb6bf', d: '#6f8791', c: '#3b4a52', v: '#22363e', n: '#2f9e62', e: '#1f7a49',
    z: '#cfc8ff', p: '#f6c35f', o: '#e8f0f2', x: '#16242b',
  };
  const ART = {
    bee: [
      '....a....a....',
      '.....a..a.....',
      '.....yyyy.....',
      '.ww..ysys..ww.',
      'wwww.kkkk.wwww',
      'wwwwwyyyywwwww',
      '.wwwwyyyywwww.',
      '..ww.kkkk.ww..',
      '.....yyyy.....',
      '.....yyyy.....',
      '.....kkkk.....',
      '......yy......',
      '......kk......',
    ],
    laptop: [
      '................',
      '..ffffffffffff..',
      '..fssssssssssf..',
      '..fsggggsssssf..',
      '..fssssssssssf..',
      '..fsbbbbbbsssf..',
      '..fssssssssssf..',
      '..fsggsssssssf..',
      '..fssssssssssf..',
      '..ffffffffffff..',
      '.mmmmmmmmmmmmmm.',
      'mmmmmddddddmmmmm',
      'mmmmmmmmmmmmmmmm',
      '................',
    ],
    server: [
      '..mmmmmmmmmmmm..',
      '..mccccccccccm..',
      '..mcgcvvvvvvcm..',
      '..mccccccccccm..',
      '..mmmmmmmmmmmm..',
      '..mccccccccccm..',
      '..mcgcvvvvvvcm..',
      '..mccccccccccm..',
      '..mmmmmmmmmmmm..',
      '..mccccccccccm..',
      '..mcycvvvvvvcm..',
      '..mccccccccccm..',
      '..mmmmmmmmmmmm..',
      '..mm........mm..',
    ],
    pi: [
      '................',
      '................',
      '.nnnnnnnnnnnnnn.',
      '.nynynynynynnnn.',
      '.nnnnnnnnnnnnff.',
      '.nnnxxxxnnnnnff.',
      '.nnnxxxxnnnnnnn.',
      '.nnnxxxxnnnnnff.',
      '.nnnxxxxnnnnnff.',
      '.nnnnnnnnnnnnnn.',
      '.nffnnfffnnnrnn.',
      '.nffnnfffnnnnnn.',
      '.eeeeeeeeeeeeee.',
      '................',
    ],
    tower: [
      '....mmmmmmmm....',
      '....mccccccm....',
      '....mcvvvvcm....',
      '....mccccccm....',
      '....mcvvvvcm....',
      '....mccccccm....',
      '....mccccccm....',
      '....mccbbccm....',
      '....mccbbccm....',
      '....mccccccm....',
      '....mcvvvvcm....',
      '....mcvvvvcm....',
      '....mccccccm....',
      '....mmmmmmmm....',
    ],
    hive: [
      '......yyyy......',
      '....yyyyyyyy....',
      '...yyyyyyyyyy...',
      '...kkkkkkkkkk...',
      '..yyyyyyyyyyyy..',
      '..yyyyyyyyyyyy..',
      '..kkkkkkkkkkkk..',
      '.yyyyyyyyyyyyyy.',
      '.yyyyyysssyyyyy.',
      '.kkkkkksssskkkk.',
      '.yyyyyysssyyyyy.',
      '..yyyyyyyyyyyy..',
      '..kkkkkkkkkkkk..',
      '...yyyyyyyyyy...',
    ],
    zzz: [
      '......zzzzz',
      '.........z.',
      '........z..',
      '.......z...',
      'zzz...zzzzz',
      '..z........',
      '.z.........',
      'zzz........',
    ],
    bot: [
      '...g...',
      '.fffff.',
      '.fyfyf.',
      '.fffff.',
      '..mmm..',
      '.mmmmm.',
      '.m.m.m.',
    ],
    'st-working': [
      'fffffff',
      'fsssssf',
      'fsggssf',
      'fsssssf',
      'fsgggsf',
      'fffffff',
      '..mmm..',
    ],
    'st-waiting': [
      'ppppppp',
      'pppkppp',
      'pppkppp',
      'pppkppp',
      'ppppppp',
      'pppkppp',
      'ppppppp',
    ],
    'st-idle': [
      'ddddddd',
      'dsssssd',
      'dsssssd',
      'dsssssd',
      'dsdsssd',
      'ddddddd',
      '..ddd..',
    ],
    plug: [
      '..o...o..',
      '..o...o..',
      '.ppppppp.',
      '.ppppppp.',
      '.ppppppp.',
      '..ppppp..',
      '...ppp...',
      '....a....',
      '....a....',
      '...aa....',
    ],
  };

  const cache = new Map();
  function svg(name) {
    let out = cache.get(name);
    if (out) return out;
    const rows = ART[name];
    let body = '';
    rows.forEach((row, y) => {
      let x = 0;
      while (x < row.length) {
        const ch = row[x];
        let w = 1;
        while (x + w < row.length && row[x + w] === ch) w++;
        if (ch !== '.') body += `<rect x="${x}" y="${y}" width="${w}" height="1" fill="${PAL[ch]}"/>`;
        x += w;
      }
    });
    out = `<svg viewBox="0 0 ${rows[0].length} ${rows.length}" shape-rendering="crispEdges" aria-hidden="true">${body}</svg>`;
    cache.set(name, out);
    return out;
  }
  const html = (name, cls) => `<span class="px ${cls || ''}" data-static="px-${name}">${svg(name)}</span>`;
  function machine(a) {
    if (a.os === 'windows') return 'tower';
    if ((a.tags || []).includes('pi')) return 'pi';
    if (a.os === 'darwin' || (a.tags || []).includes('laptop')) return 'laptop';
    return 'server';
  }
  function mount() {
    document.querySelectorAll('[data-sprite]').forEach((el) => { el.innerHTML = svg(el.dataset.sprite); });
  }
  return { svg, html, machine, mount };
})();
