// Shows a change, file by file, with the second agent's findings at the lines they are about.
import { h, memo } from './dom.js';
import { set, ui } from './parts.js';
import { serious } from './gate.js';
import { inline } from './text.js';
import { count } from './words.js';

const LIMIT = 400;
const STATUS = { added: 'new file', deleted: 'deleted', removed: 'deleted', renamed: 'renamed', modified: '' };

export function parse(patch) {
  const lines = [];
  let a = 0;
  let b = 0;
  let inHunk = false;
  for (const l of String(patch || '').split('\n')) {
    const m = l.match(/^@@ -(\d+)(?:,\d+)? \+(\d+)(?:,\d+)? @@ ?(.*)/);
    if (m) { a = +m[1]; b = +m[2]; inHunk = true; if (a > 1 || b > 1) lines.push({ t: 'hunk', s: m[3] }); }
    else if (!inHunk || l.startsWith('\\')) continue;
    else if (l[0] === '+') lines.push({ t: 'add', s: l.slice(1), b: b++ });
    else if (l[0] === '-') lines.push({ t: 'del', s: l.slice(1), a: a++ });
    else if (l[0] === ' ') lines.push({ t: 'same', s: l.slice(1), a: a++, b: b++ });
  }
  return lines;
}

// Why a person cannot see what changed in this file, or nothing when all of it is here. The machine says so; a
// binary or missing patch counts too, so that nothing slips by unsaid.
export function unseen(f, d) {
  if (f.unseen) return f.unseen;
  if (/^(Binary files |GIT binary patch)/m.test(f.patch || '')) return 'It is not text.';
  if (d.truncated && !f.patch) return 'The whole change is too big to send here.';
  return '';
}
export const unseenIn = (d) => (d?.files || []).filter((f) => unseen(f, d));

const TAG = { add: 'ins', del: 'del', same: 'span' };

function fileView(f, findings, i, hidden, where) {
  const k = `file-${f.path}`;
  const lines = parse(f.patch);
  const all = ui[`${k}-all`];
  const shown = all ? lines : lines.slice(0, LIMIT);
  const placed = new Set();
  const notes = (n) => findings.filter((x) => x.line === n && !placed.has(x)).map((x) => { placed.add(x); return note(x); });
  const body = shown.map((l) => (l.t === 'hunk' ? h('div', { class: 'hunk' }, l.s || '⋯')
    : [h(TAG[l.t], { class: 'l', 'data-a': l.a || ' ', 'data-b': l.b || ' ' }, l.s || ' '), l.b && notes(l.b)]));
  const rest = findings.filter((x) => !placed.has(x)).map(note);
  return h('details', { class: `file ${hidden ? 'unseen' : ''}`, open: ui[k] ?? (hidden || lines.length < 1500), id: `file-${i}`, ontoggle: (e) => { ui[k] = e.target.open; } },
    h('summary', null,
      h('span', { class: 'path' }, f.old_path && f.old_path !== f.path ? `${f.old_path} → ${f.path}` : f.path),
      hidden && h('span', { class: 'tag fail' }, 'Not shown'),
      STATUS[f.status] && h('span', { class: 'dim' }, STATUS[f.status]),
      f.added > 0 && h('span', { class: 'plus', 'aria-label': `${f.added} lines added` }, `+${f.added}`), f.removed > 0 && h('span', { class: 'minus', 'aria-label': `${f.removed} lines removed` }, `−${f.removed}`)),
    rest,
    hidden && h('div', { class: 'unseen-note' }, h('p', null, h('strong', null, 'You cannot see here what changed in this file.')), h('p', null, `${hidden} Open it on ${where} before you approve.`)),
    lines.length ? h('div', { class: 'code', tabindex: '0', role: 'group', 'aria-label': `Changes in ${f.path}` }, h('div', { class: 'code-in' }, body))
      : !hidden && h('p', { class: 'note' }, /^new mode /m.test(f.patch || '') ? 'The words are the same. What changed is whether this file may be run as a program.' : 'No words changed. The file is empty, or it only moved.'),
    lines.length > shown.length && h('button', { type: 'button', class: 'btn small more', onclick: () => set(`${k}-all`, true) }, `Show the other ${count(lines.length - shown.length, 'line')}`));
}

const note = (f) => h('div', { class: `finding ${serious(f) ? 'high' : ''}` }, h('p', null, h('span', { class: 'sev' }, { medium: 'Worth a look', low: 'Small' }[f.severity] || 'Serious'), ' ', inline(f.text)));

export function diffView(d, review, where = 'the machine') {
  const hidden = unseenIn(d);
  const files = [...hidden, ...(d.files || []).filter((f) => !hidden.includes(f))]; // what cannot be seen comes first
  if (!files.length) return h('p', { class: 'note' }, 'No files have changed yet.');
  const add = files.reduce((n, f) => n + f.added, 0);
  const del = files.reduce((n, f) => n + f.removed, 0);
  const findings = review?.findings || [];
  return h('div', { class: 'diff' },
    h('p', { class: 'dim diff-sum' }, `${count(files.length, 'file')} changed`, (add > 0 || del > 0) && [', ', h('span', { class: 'plus' }, `${count(add, 'line')} added`)], del > 0 && [', ', h('span', { class: 'minus' }, `${count(del, 'line')} removed`)]),
    hidden.length > 0 && h('p', { class: 'unseen-note', role: 'alert' }, h('strong', null, `${count(hidden.length, 'changed file')} cannot be shown here.`), ' What you read below is not the whole change.'),
    files.map((f, i) => memo(f.path, [f, review, where, ui[`file-${f.path}-all`]], () => fileView(f, findings.filter((x) => x.file === f.path), i, unseen(f, d), where))));
}
