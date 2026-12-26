// Signing in, signing up, invitations, and your own settings.
import * as api from './api.js';
import { h, redraw } from './dom.js';
import { S, attempt, boot, can, dropCache, fetched, switchOrg, toast } from './store.js';
import { busy, button, copyable, field, input, loading, page, set, submits, ui } from './parts.js';
import { barrier } from './gate.js';
import { PRODUCT, ago, count, size } from './words.js';

const UP = { checks: 'pass', review: 'pass', you: 'pass' };
const DOWN = { checks: 'todo', review: 'todo', you: 'turn' };

function door(title, ...kids) {
  return h('main', { class: 'door', id: 'main' }, h('div', { class: 'door-in' },
    h('p', { class: 'word' }, PRODUCT), barrier(ui.in ? UP : DOWN, ui.in, ui.in ? 'The barrier goes up' : 'A closed barrier'),
    h('h1', { tabindex: '-1' }, title), kids));
}

async function enter(work) {
  ui.wrong = '';
  try {
    const to = await work();
    set('in', true);
    await new Promise((r) => setTimeout(r, 350));
    if (/^#\/(invite|sign|setup|reset)/.test(location.hash)) location.hash = typeof to === 'string' ? to : '#/';
    await boot();
  } catch (e) { ui.wrong = e.message; }
}

const withPasskey = busy('key', () => enter(async () => {
  const { publicKey } = await api.post('/api/passkeys/login/begin');
  await api.post('/api/passkeys/login/finish', { credential: await api.usePasskey(publicKey) });
}));
const signIn = busy('go', () => enter(() => api.post('/api/login', { email: (ui.email || '').trim(), password: ui.password || '' })));
const signUp = busy('go', () => enter(() => api.post('/api/signup', { name: (ui.name || '').trim(), email: (ui.email || '').trim(), password: ui.password || '', org_name: (ui.org || '').trim(), ...(setup() && { setup: setup() }) })));
const setup = () => (/^#\/setup\/(.+)/.exec(location.hash) || [])[1];

const wrong = () => ui.wrong && h('p', { class: 'note bad', role: 'alert' }, ui.wrong);
const submit = (label) => h('button', { class: 'btn main big', disabled: !!ui.go }, ui.go ? 'One moment…' : label);
const secret = (fresh) => field('Password', input('password', { type: 'password', autocomplete: fresh ? 'new-password' : 'current-password', required: true, minlength: fresh ? 10 : null }), fresh && 'At least 10 characters. A few words in a row is good.');

export function signedOut(route) {
  const so = S.signedOut || {};
  if (route.name === 'invite') return invited(route.id);
  if (route.name === 'reset') return reset(route.id);
  if (so.mode === 'local') {
    return door('Open it from your terminal', h('p', null, 'This page belongs to the person using this machine. Run this to get a fresh link:'), copyable('gatehouse up'));
  }
  if (so.signup === 'setup' && route.name !== 'setup') {
    return door('This board is new', h('p', null, 'Nobody owns it yet. Open the setup link that this printed when it started:'), copyable('gatehouse serve'));
  }
  if (route.name === 'setup' || (route.name === 'signup' && so.signup === 'open')) {
    return door(route.name === 'setup' ? 'Set up your board' : 'Start a team', h('form', { onsubmit: signUp },
      field('Your name', input('name', { autocomplete: 'name', required: true })), field('Work email', input('email', { type: 'email', autocomplete: 'username', required: true })),
      field('Team or company', input('org', { autocomplete: 'organization', required: true })), secret(true), wrong(), submit('Create the team')),
    h('p', { class: 'dim' }, 'Already have an account? ', h('a', { href: '#/' }, 'Sign in')));
  }
  return door('Sign in', h('form', { onsubmit: signIn },
    field('Email', input('email', { type: 'email', autocomplete: 'username webauthn', required: true })), secret(false), wrong(), submit('Sign in')),
  api.passkeysWork() && button(ui.key ? 'Waiting for your passkey…' : 'Use a passkey instead', withPasskey, { class: 'btn big', disabled: !!ui.key }),
  h('p', { class: 'dim' }, 'Forgot your password? Ask an owner or admin of your team for a reset link.'),
  h('p', { class: 'dim' }, so.signup === 'invite' ? 'New here? Ask someone on your team for an invitation link.' : ['New here? ', h('a', { href: '#/signup' }, 'Start a team')]));
}

export function invited(token) {
  return loadingDoor(fetched(`/api/invites/${encodeURIComponent(token)}`), (d) => {
    const accept = busy('go', () => enter(() => api.post('/api/invites/accept', S.me ? { token } : { token, name: (ui.name || '').trim(), password: ui.password || '' })));
    if (S.me) return door(`Join ${d.org_name}`, h('p', null, `You are signed in as ${S.me.user.email || S.me.user.name}.`), wrong(), button('Join the team', accept, { class: 'btn main big', disabled: !!ui.go }));
    if (d.has_account) return door(`Join ${d.org_name}`, h('p', null, `You already have an account for ${d.email}. Sign in, and you join straight after.`), h('form', { onsubmit: busy('go', () => enter(async () => { await api.post('/api/login', { email: d.email, password: ui.password || '' }); await api.post('/api/invites/accept', { token }); })) }, secret(false), wrong(), submit('Sign in and join')));
    return door(`Join ${d.org_name}`, h('p', null, `This invitation is for ${d.email}.`), h('form', { onsubmit: accept }, field('Your name', input('name', { autocomplete: 'name', required: true })), h('input', { type: 'hidden', autocomplete: 'username', value: d.email }), secret(true), wrong(), submit('Join the team')));
  });
}
const keysStay = (n) => `${count(n, 'passkey')} can still sign in to this account. A new password does not remove ${n === 1 ? 'it' : 'them'}. Look through your passkeys in your settings, and remove any you do not know.`;

// Opened from a reset link.
export function reset(token) {
  const save = busy('go', () => enter(async () => {
    const r = await api.post('/api/reset', { token, password: ui.password || '' });
    return r.passkeys > 0 ? '#/you' : '#/'; // straight to the list worth looking through
  }));
  return loadingDoor(fetched(`/api/reset/${encodeURIComponent(token)}`), (d) => door('Choose a new password', h('p', null, `For ${d.email}. You are signed in straight after.`), d.passkeys > 0 && h('p', { class: 'note bad' }, keysStay(d.passkeys)),
    h('form', { onsubmit: save }, h('input', { type: 'hidden', autocomplete: 'username', value: d.email }), secret(true), wrong(), submit('Save and sign in'))), 'link');
}
const loadingDoor = (c, view, what = 'invitation') => (c.data ? view(c.data) : door(c.error ? `This ${what} does not work` : 'One moment', c.error && h('p', null, what === 'link' ? c.error : `${c.error} Ask the person who sent it for a new one.`), c.error && h('a', { href: '#/', class: 'btn' }, 'Go to sign in')));

// Signed in, but in no team: just made an account through a team that removed them, for example.
export function teamless() {
  const make = busy('go', async () => { ui.wrong = ''; try { await api.post('/api/orgs', { name: (ui.org || '').trim() }); await boot(); } catch (e) { ui.wrong = e.message; } });
  return door('You are not in a team', h('p', null, 'Open an invitation link to join one, or start your own.'),
    h('form', { onsubmit: make }, field('Name of your team', input('org', { required: true })), wrong(), submit('Start a team')),
    button('Sign out', async () => { if (await attempt(() => api.post('/api/logout'))) location.reload(); }, { class: 'btn quiet' }));
}

// ---- You ----

export const theme = {
  get() { try { return localStorage.getItem('theme') || 'auto'; } catch { return 'auto'; } },
  set(v) { try { localStorage.setItem('theme', v); } catch { /* storage is blocked */ } theme.apply(v); redraw(); },
  apply(v = theme.get()) { if (v === 'auto') document.documentElement.removeAttribute('data-theme'); else document.documentElement.dataset.theme = v; },
};

const pushWorks = () => 'serviceWorker' in navigator && 'PushManager' in window && 'Notification' in window;

const turnOn = busy('push', async () => {
  if (await Notification.requestPermission() !== 'granted') return toast('Notifications are blocked for this page. Allow them in your browser settings, then try again.', true);
  await attempt(async () => {
    const reg = await navigator.serviceWorker.ready;
    const { key } = await api.get('/api/push/key');
    const raw = Uint8Array.from(atob(key.replace(/-/g, '+').replace(/_/g, '/')), (c) => c.charCodeAt(0));
    const sub = await reg.pushManager.subscribe({ userVisibleOnly: true, applicationServerKey: raw });
    await api.post('/api/push/subscribe', sub.toJSON());
    toast('Done. You will hear when an agent needs you.');
  });
});

const addKey = busy('addkey', async () => {
  const r = await attempt(async () => {
    const { publicKey } = await api.post('/api/passkeys/register/begin');
    const device = navigator.userAgentData?.platform || (/iPhone|iPad|Android|Mac|Windows|Linux/.exec(navigator.userAgent) || ['This device'])[0];
    return api.post('/api/passkeys/register/finish', { name: device, credential: await api.makePasskey(publicKey) });
  });
  if (r) { dropCache('/api/passkeys'); toast('Passkey added.'); }
});

// A new password switches notifications off everywhere; this browser asked for them itself, so it asks again.
async function hearAgain() {
  if (S.sample || !pushWorks()) return;
  const sub = await (await navigator.serviceWorker.getRegistration())?.pushManager.getSubscription();
  if (sub) await api.post('/api/push/subscribe', sub.toJSON());
}

const newPassword = (how) => busy('repass', async () => {
  const password = ui.fresh || '';
  if (password.length < 10) return toast('The new password needs at least 10 characters.', true);
  const r = await attempt(async () => {
    if (how !== 'passkey') return api.post('/api/me/password', { password, old: ui.old || '' });
    const { publicKey } = await api.post('/api/me/password/begin');
    return api.post('/api/me/password', { password, passkey: await api.usePasskey(publicKey) });
  });
  if (!r) return;
  Object.assign(ui, { old: '', fresh: '', changing: false, changed: r });
  await hearAgain().catch(() => toast('Your password is changed, but notifications are now off on this device. Turn them on again above.', true));
});

function passwordForm() {
  if (!ui.changing) return h('section', null, h('h2', null, 'Password'),
    ui.changed && h('div', { role: 'status' }, h('p', null, 'Your password is changed. Every other browser is signed out, and has to turn notifications on again.'), ui.changed.passkeys > 0 && h('p', { class: 'note bad' }, keysStay(ui.changed.passkeys))),
    button('Change my password', () => set('changing', true), { class: 'btn' }));
  const key = S.me.features?.passkeys && api.passkeysWork() && fetched('/api/passkeys').data?.passkeys.length > 0;
  return h('section', null, h('h2', null, 'Password'), h('form', { class: 'repass' },
    h('input', { type: 'hidden', autocomplete: 'username', value: S.me.user.email }),
    field('New password', input('fresh', { type: 'password', autocomplete: 'new-password' }), 'At least 10 characters. A few words in a row is good.'),
    field('Password you have now', input('old', { type: 'password', autocomplete: 'current-password' })),
    h('div', { class: 'answers' }, h('button', { class: 'btn main', disabled: !!ui.repass, ...submits(newPassword()) }, ui.repass ? 'Saving…' : 'Change it'),
      key && button('I forgot it, use my passkey', newPassword('passkey'), { class: 'btn', disabled: !!ui.repass }),
      button('Never mind', () => { ui.old = ''; ui.fresh = ''; set('changing', false); }, { class: 'btn quiet' }))));
}


function room() {
  const u = fetched('/api/org').data?.usage;
  if (!u?.bytes_max) return null;
  const tidy = busy('tidy', async () => {
    if (!ui.sure) { ui.sure = true; return; }
    const r = await attempt(() => api.post('/api/org/tidy', { days: 30 }));
    ui.sure = false;
    if (r) { dropCache('/api/org'); toast(r.freed ? `Done. ${size(r.freed)} is free again.` : 'There was nothing old enough to clear.'); }
  });
  return h('section', null, h('h2', null, 'Space'), h('p', null, `${size(u.bytes)} of ${size(u.bytes_max)} used, by ${count(u.tasks, 'task')}.`),
    (u.notices || []).map((n) => h('p', { class: 'note bad', key: n }, n)),
    can('owner') && [ui.sure && h('p', { class: 'note' }, 'This removes what agents said and did, step by step, in tasks that finished more than 30 days ago. Results, approvals and the record stay.'),
      button(ui.tidy ? 'Clearing…' : ui.sure ? 'Yes, clear it' : 'Clear old step-by-step notes', tidy, { class: 'btn', disabled: !!ui.tidy })]);
}

export function you() {
  const u = S.me.user;
  const team = S.me.mode === 'team';
  return page(u.name || 'You', team ? `${u.email}. ${S.me.role[0].toUpperCase()}${S.me.role.slice(1)} of ${S.me.org.name}.` : null,
    h('nav', { class: 'menu', 'aria-label': 'More' }, [['#/projects', 'Projects and machines'], ['#/people', 'People'], ['#/record', 'The record'], ['#/history', 'History'], team && ['#/plan', 'Plan']].filter(Boolean).map(([href, n]) => h('a', { href, key: href }, n))),
    S.me.orgs?.length > 1 && h('section', null, h('h2', null, 'Team'), h('select', { class: 'input', 'aria-label': 'Team', onchange: (e) => { switchOrg(e.target.value); location.hash = '#/'; } }, S.me.orgs.map((o) => h('option', { value: o.id, key: o.id, selected: o.id === S.me.org.id }, o.name)))),
    h('section', null, h('h2', null, 'Notifications'), h('p', null, 'Get a message when an agent asks something or a change is ready to approve. Tap it to answer.'),
      S.sample ? h('p', { class: 'note' }, 'Not in the sample.')
        : !S.me.features?.push ? h('p', { class: 'note' }, 'This Gatehouse does not send notifications.')
          : pushWorks() ? button(ui.push ? 'Turning on…' : 'Turn on for this device', turnOn, { class: 'btn', disabled: !!ui.push })
            : h('p', { class: 'note' }, 'This browser cannot do it as it is. On an iPhone, first use Share, then Add to Home Screen, and open it from there.')),
    team && api.passkeysWork() && h('section', null, h('h2', null, 'Passkeys'), h('p', null, 'Sign in with your fingerprint, face or a security key. No password to steal.'),
      loading(fetched('/api/passkeys'), (d) => h('div', { class: 'rows' }, d.passkeys.map((k) => h('div', { class: 'item person', key: k.id }, h('div', null, h('strong', null, k.name), h('p', { class: 'dim' }, `Added ${ago(k.created_at)}${k.last_used ? `, last used ${ago(k.last_used)}` : ''}`)),
        button('Remove', async () => { if (await attempt(() => api.del(`/api/passkeys/${encodeURIComponent(k.id)}`))) dropCache('/api/passkeys'); redraw(); }, { class: 'btn quiet small' }))))),
      button(ui.addkey ? 'Waiting for your device…' : 'Add a passkey', addKey, { class: 'btn', disabled: !!ui.addkey })),
    team && passwordForm(),
    can('admin') && room(),
    h('section', null, h('h2', null, 'Look'), h('div', { class: 'choice', role: 'radiogroup', 'aria-label': 'Look' }, [['auto', 'Same as my device'], ['light', 'Light'], ['dark', 'Dark']].map(([v, n]) => h('label', { class: 'pick', key: v, 'data-on': theme.get() === v }, h('input', { type: 'radio', name: 'look', checked: theme.get() === v, onchange: () => theme.set(v) }), n)))),
    team && !S.sample && button('Sign out', async () => { if (await attempt(() => api.post('/api/logout'))) { location.hash = '#/'; location.reload(); } }, { class: 'btn' }));
}
