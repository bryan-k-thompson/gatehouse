// Turns an agent's plain text into readable blocks: paragraphs, lists, headings and code. Nothing else.
import { h } from './dom.js';

const INLINE = /(`[^`\n]+`)|(\*\*[^*\n]+\*\*)|(https?:\/\/[^\s<>()"'`]*[^\s<>()"'`.,;:!?])/g;

export function inline(text) {
  const s = String(text || '');
  const out = [];
  let at = 0;
  for (const m of s.matchAll(INLINE)) {
    out.push(s.slice(at, m.index));
    if (m[1]) out.push(h('code', null, m[1].slice(1, -1)));
    else if (m[2]) out.push(h('strong', null, m[2].slice(2, -2)));
    else out.push(h('a', { href: m[3], target: '_blank', rel: 'noopener noreferrer nofollow' }, m[3]));
    at = m.index + m[0].length;
  }
  out.push(s.slice(at));
  return out;
}

export function prose(text) {
  const out = [];
  let list = null;
  let para = [];
  const end = () => {
    if (para.length) out.push(h('p', null, inline(para.join('\n'))));
    if (list) out.push(h(list.tag, null, list.items.map((i) => h('li', null, inline(i)))));
    para = [];
    list = null;
  };
  const lines = String(text || '').split('\n');
  for (let i = 0; i < lines.length; i++) {
    const l = lines[i];
    if (/^\s*```/.test(l)) {
      end();
      const code = [];
      while (++i < lines.length && !/^\s*```/.test(lines[i])) code.push(lines[i]);
      out.push(h('pre', { tabindex: '0' }, h('code', null, code.join('\n'))));
      continue;
    }
    const item = l.match(/^\s*(?:[-*•]|(\d+)[.)])\s+(.*)/);
    const head = l.match(/^#{1,6}\s+(.*)/);
    if (!l.trim()) end();
    else if (head) { end(); out.push(h('p', { class: 'lead' }, inline(head[1]))); }
    else if (item) {
      const tag = item[1] ? 'ol' : 'ul';
      if (!list || list.tag !== tag) { end(); list = { tag, items: [] }; }
      list.items.push(item[2]);
    } else if (list && /^\s{2,}/.test(l)) list.items[list.items.length - 1] += ' ' + l.trim();
    else { if (list) end(); para.push(l); }
  }
  end();
  return out;
}
