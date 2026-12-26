// A very small view layer: h() describes elements, render() makes the page match.
// Text always becomes a text node, so nothing an agent or person wrote can turn into markup.

const SVG = new Set(['svg', 'g', 'path', 'rect', 'circle', 'line', 'defs', 'pattern', 'clipPath']);
const LIVE = new Set(['value', 'checked', 'disabled', 'selected', 'open', 'indeterminate']);

export function h(tag, props, ...kids) {
  const p = props || {};
  return { tag, props: p, key: p.key, kids: flat(kids, []) };
}

// memo skips a subtree when nothing it depends on has changed. It keeps long lists fast.
export function memo(key, deps, make) {
  return { tag: 'memo', key, deps, make, props: {} };
}

function flat(kids, out) {
  for (const k of kids) {
    if (k === null || k === undefined || k === false || k === true) continue;
    if (Array.isArray(k)) flat(k, out);
    else if (typeof k === 'object') out.push(k);
    else out.push({ tag: '#', text: String(k) });
  }
  return out;
}

export function render(root, vnode) {
  const next = flat([vnode], []);
  patchKids(root, root._kids || [], next);
  root._kids = next;
}

// Only ordinary web links and links inside this page. Anything else, such as javascript:, is dropped.
export function safeUrl(u) {
  return typeof u === 'string' && /^(https?:\/\/|#|\.\/|\/(?!\/)|blob:)/i.test(u) ? u : null;
}

function create(v, svg) {
  if (v.tag === '#') return (v.el = document.createTextNode(v.text));
  if (v.tag === 'memo') {
    v.inner = v.make();
    return (v.el = create(v.inner, svg));
  }
  const inSvg = svg || SVG.has(v.tag);
  const el = inSvg ? document.createElementNS('http://www.w3.org/2000/svg', v.tag) : document.createElement(v.tag);
  v.el = el;
  patchKids(el, [], v.kids, inSvg);
  setProps(el, {}, v.props);
  if (v.props.ref) queueMicrotask(() => v.props.ref(el));
  return el;
}

function setProps(el, was, now) {
  for (const k in was) if (!(k in now)) setProp(el, k, null);
  for (const k in now) {
    if (k === 'key' || k === 'ref') continue;
    if (k === 'value' || k === 'checked') {
      if (el[k] !== now[k]) el[k] = now[k];
    } else if (was[k] !== now[k]) setProp(el, k, now[k]);
  }
}

function setProp(el, k, v) {
  if (k.startsWith('on')) el[k] = v || null;
  else if (LIVE.has(k)) el[k] = v ?? (k === 'value' ? '' : false);
  else {
    if (k === 'href' || k === 'src') v = safeUrl(v);
    if (v === null || v === undefined || v === false) el.removeAttribute(k);
    else el.setAttribute(k, v === true && !/^(data|aria)-/.test(k) ? '' : v);
  }
}

function patch(old, v, svg) {
  if (v.tag === 'memo') {
    if (old.deps.length === v.deps.length && old.deps.every((d, i) => Object.is(d, v.deps[i]))) {
      v.inner = old.inner;
      return (v.el = old.el);
    }
    v.inner = v.make();
    if (v.inner.tag !== old.inner.tag) {
      const el = create(v.inner, svg);
      old.el.replaceWith(el);
      return (v.el = el);
    }
    return (v.el = patch(old.inner, v.inner, svg));
  }
  v.el = old.el;
  if (v.tag === '#') {
    if (old.text !== v.text) v.el.data = v.text;
    return v.el;
  }
  patchKids(v.el, old.kids, v.kids, svg || SVG.has(v.tag));
  setProps(v.el, old.props, v.props);
  return v.el;
}

function patchKids(el, olds, news, svg) {
  const keyed = new Map();
  const loose = [];
  for (const o of olds) (o.key !== undefined ? keyed.set(o.key, o) : loose.push(o));
  const used = new Set();
  let li = 0;
  const pairs = news.map((v) => {
    let o;
    if (v.key !== undefined) {
      o = keyed.get(v.key);
      if (o && o.tag !== v.tag) o = undefined;
    } else {
      const j = loose.findIndex((x, i) => i >= li && x.tag === v.tag);
      if (j >= 0) { o = loose[j]; li = j + 1; }
    }
    if (o) used.add(o);
    return o;
  });
  for (const o of olds) if (!used.has(o)) o.el.remove();
  let at = el.firstChild;
  news.forEach((v, i) => {
    const node = pairs[i] ? patch(pairs[i], v, svg) : create(v, svg);
    if (node === at) at = at.nextSibling;
    else el.insertBefore(node, at);
  });
}

let queued = false;
let draw = () => {};
export const onRedraw = (fn) => { draw = fn; };
export function redraw() {
  if (queued) return;
  queued = true;
  const go = () => { if (queued) { queued = false; draw(); } };
  // A hidden tab gets no animation frames; it still has to keep its title and badge right.
  if (document.hidden) setTimeout(go, 50); else requestAnimationFrame(go);
}
