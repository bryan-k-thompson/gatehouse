// Small pieces shared by several screens.
import { h, redraw } from './dom.js';
import { toast } from './store.js';

export const ui = {}; // what is typed, ticked and opened on the current screen; emptied when the screen changes
export const set = (k, v) => { ui[k] = v; redraw(); };

export function button(label, onclick, props = {}) {
  return h('button', { type: 'button', class: 'btn', ...props, onclick }, label);
}

// busy runs work once at a time and disables its button meanwhile.
export function busy(key, work) {
  return async (e) => {
    e?.preventDefault?.();
    if (ui[key]) return;
    set(key, true);
    try { await work(e); } finally { ui[key] = false; redraw(); }
  };
}

// submits goes on a form's button instead of onsubmit on the form: a page inside a locked-down frame never gets
// submit events. Enter in a field presses this button too.
export const submits = (work) => ({ onclick: (e) => { e.preventDefault(); if (e.currentTarget.form.reportValidity()) work(e); } });

export function field(label, control, hint) {
  const id = control.props.id;
  return h('div', { class: 'field' }, h('label', { for: id }, label), control, hint && h('p', { class: 'hint', id: `${id}-hint` }, hint));
}

export function input(key, props = {}) {
  return h('input', { id: `f-${key}`, class: 'input', value: ui[key] ?? '', oninput: (e) => { ui[key] = e.target.value; props.live && redraw(); }, ...props, live: null });
}

export function copyable(text, label = 'Copy') {
  return h('div', { class: 'copy' },
    h('code', { tabindex: '0' }, text),
    button(label, async () => {
      try { await navigator.clipboard.writeText(text); toast('Copied.'); } catch { toast('Copying is blocked here. Select the text and copy it yourself.', true); }
    }, { class: 'btn small', 'aria-label': `Copy: ${text}` }));
}

export function choice(name, options, value, pick) {
  return h('div', { class: 'choice', role: 'radiogroup', 'aria-label': name },
    options.map((o) => h('label', { class: 'pick', key: o.value, 'data-on': o.value === value, 'data-off': o.off },
      h('input', { type: 'radio', name, value: o.value, checked: o.value === value, disabled: o.off, onchange: () => pick(o.value) }),
      h('span', { class: 'pick-main' }, o.label), o.note && h('span', { class: 'pick-note' }, o.note))));
}

export const page = (title, intro, ...kids) => h('div', { class: 'page' },
  h('h1', { tabindex: '-1' }, title), intro && h('p', { class: 'intro' }, intro), kids);

export const loading = (c, view) => (c.data ? view(c.data)
  : c.error ? h('p', { class: 'note bad' }, c.error) : h('p', { class: 'note', role: 'status' }, 'Loading…'));

const reduced = () => matchMedia('(prefers-reduced-motion: reduce)').matches;
export const scrollTo = (el) => el?.scrollIntoView({ behavior: reduced() ? 'auto' : 'smooth', block: 'start' });
