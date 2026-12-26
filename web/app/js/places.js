// Projects and machines; people and roles.
import * as api from './api.js';
import { h, redraw } from './dom.js';
import { ROLES, S, attempt, can, dropCache, fetched, isMe, toast } from './store.js';
import { busy, button, copyable, field, input, loading, page, set, submits, ui } from './parts.js';
import { ago, agentName, count, roleWords, until, when } from './words.js';
import { prose } from './text.js';
import { projectForm } from './new.js';

const OS = { darwin: 'Mac', linux: 'Linux', windows: 'Windows' };
const getCode = busy('code-busy', async () => { ui.code = await attempt(() => api.post('/api/runners/code')); });

export function connectMachine() {
  if (!can('admin')) return h('p', { class: 'note' }, 'Ask an owner or admin of your team to connect a machine.');
  const c = ui.code;
  const url = c?.url || location.origin;
  return h('div', { class: 'connect' },
    !c ? button(ui['code-busy'] ? 'Getting a code…' : 'Connect a machine', getCode, { class: 'btn main' })
      : [h('p', null, 'On that machine, run this. It connects by itself, and this page shows it when it does.'), copyable(`gatehouse join ${url} ${c.code}`),
        h('p', { class: 'hint' }, `The code can be used once. It ${until(c.expires_at)}. `, h('button', { type: 'button', class: 'link', onclick: getCode }, 'Get a new one'))]);
}

function machine(r) {
  const off = r.online === false;
  return h('section', { class: 'panel', key: r.id },
    h('div', { class: 'panel-head' }, h('h3', null, r.name), h('span', { class: `tag ${off ? 'fail' : 'pass'}` }, off ? 'Out of touch' : 'Connected'),
      h('span', { class: 'dim' }, `${OS[r.os] || r.os}${off && r.last_seen ? `, last seen ${ago(r.last_seen)}` : ''}`)),
    h('ul', { class: 'agents' }, (r.agents || []).map((a) => h('li', { key: a.name },
      h('span', { class: `dot ${a.installed && a.signed_in ? 'pass' : 'todo'}` }), h('strong', null, a.label || agentName(a.name)),
      h('span', { class: 'dim' }, a.installed && a.signed_in ? `ready${a.version ? `, version ${a.version}` : ''}` : a.installed ? 'not signed in' : 'not installed'),
      !(a.installed && a.signed_in) && a.fix && copyable(a.fix)))),
    can('admin') && S.me.mode === 'team' && button('Disconnect', async () => {
      if (ui.drop !== r.id) return set('drop', r.id);
      if (await attempt(() => api.del(`/api/runners/${encodeURIComponent(r.id)}`))) S.runners = S.runners.filter((x) => x.id !== r.id);
      set('drop', null);
    }, { class: 'btn quiet small' }), ui.drop === r.id && h('p', { class: 'note bad' }, `Tasks running on ${r.name} can no longer be followed or approved from here. Press Disconnect again to go ahead.`));
}

export function projects() {
  return page('Projects and machines', 'Agents run on your own machines, next to your code. The code stays there; this page only fetches a change when you open it.',
    h('section', null, h('h2', null, 'Projects'),
      S.projects.length ? h('div', { class: 'rows' }, S.projects.map((p) => h('div', { class: 'item', key: p.id },
        h('div', null, h('strong', null, p.name), ' ', h('span', { class: 'dim' }, p.path)),
        h('p', { class: 'dim' }, p.checks?.length ? ['Checks: ', p.checks.map((c, i) => [i > 0 && ', ', h('code', { title: c.command }, c.name)])] : 'No checks found. Add some in a file called .gatehouse.json, so changes are tested before you see them.'),
        h('p', { class: 'dim' }, `Finished work goes into ${p.base}${p.merge === 'pull_request' ? ' through a pull request' : ''}.`))))
        : h('p', { class: 'note' }, S.runners.length ? 'No project yet.' : 'Connect a machine first, then add the folders you work in.'),
      can('member') && S.runners.length > 0 && projectForm()),
    h('section', null, h('h2', null, 'Machines'), S.runners.map(machine), (S.me.mode === 'team' || !S.runners.length) && connectMachine()));
}

// ---- People ----

const invite = busy('inviting', async () => {
  const email = (ui.email || '').trim();
  if (!/^\S+@\S+$/.test(email)) return toast('That does not look like an email address.', true);
  const r = await attempt(() => api.post('/api/invites', { email, role: ui.role || 'member' }));
  if (r) { ui.link = { email, url: r.link }; ui.email = ''; dropCache('/api/members'); }
});

function roleSelect(value, onchange, label, disabled) {
  return h('select', { class: 'input', 'aria-label': label, disabled, onchange: (e) => onchange(e.target.value) },
    ROLES.slice().reverse().filter((r) => r !== 'owner' || S.me.role === 'owner' || value === 'owner').map((r) => h('option', { value: r, key: r, selected: r === value }, r[0].toUpperCase() + r.slice(1))));
}

async function changeOrg(body) {
  const was = { ...S.me.org };
  Object.assign(S.me.org, body);
  if (await attempt(() => api.patch('/api/org', body))) toast('Saved.'); else { S.me.org = was; redraw(); }
}

export function people() {
  if (S.me.mode === 'local') {
    return page('People', 'It is just you here. Gatehouse is running on this machine and only you can open it.',
      h('section', { class: 'panel' }, h('h3', null, 'Working with others?'),
        h('p', null, 'Run a shared Gatehouse on a server your team can reach, then connect each machine to it. Everyone signs in, and each person can look, answer or approve as you decide.'), copyable('gatehouse serve --url https://gatehouse.example.com')));
  }
  const manage = can('admin');
  return page('People', null,
    h('section', null, loading(fetched('/api/members'), (d) => [
      h('div', { class: 'rows' }, d.members.map((m) => h('div', { class: 'item person', key: m.id },
        h('div', null, h('strong', null, m.name || m.email), isMe(m.id) && h('span', { class: 'dim' }, ' (you)'), h('p', { class: 'dim' }, m.email)),
        manage && !isMe(m.id) && !(m.role === 'owner' && S.me.role !== 'owner') ? roleSelect(m.role, async (role) => { if (await attempt(() => api.patch(`/api/members/${encodeURIComponent(m.id)}`, { role }))) { m.role = role; toast(`${m.name || m.email} is now ${role === 'admin' || role === 'owner' ? 'an' : 'a'} ${role}.`); } else dropCache('/api/members'); }, `Role of ${m.name || m.email}`)
          : h('span', { class: 'tag' }, m.role),
        m.can_reset && button('Make a reset link', async () => {
          const r = await attempt(() => api.post(`/api/members/${encodeURIComponent(m.id)}/reset`));
          if (r) set('reset', { who: m.id, ...r });
        }, { class: 'btn quiet small' }),
        manage && !isMe(m.id) && button(ui.remove === m.id ? 'Yes, remove' : 'Remove', async () => {
          if (ui.remove !== m.id) return set('remove', m.id);
          const r = await attempt(() => api.del(`/api/members/${encodeURIComponent(m.id)}`));
          if (r) { dropCache('/api/members'); if (r.machines?.length) toast(`${m.name} is removed, and ${r.machines.join(', ')} is disconnected because they connected it.`); }
          set('remove', null);
        }, { class: 'btn quiet small' }),
        ui.reset?.who === m.id && h('div', { class: 'reset-link', role: 'status' }, h('p', null, `Send this link to ${m.name || m.email} yourself. Whoever opens it can choose a new password for that account. It can be used once, and ${until(ui.reset.expires_at)}.`), copyable(ui.reset.link))))),
      d.invites?.length > 0 && [h('h2', null, 'Invited'), h('div', { class: 'rows' }, d.invites.map((i) => h('div', { class: 'item person', key: i.id }, h('div', null, h('strong', null, i.email), h('p', { class: 'dim' }, `As ${i.role}. The link ${until(i.expires_at)}.`)),
        manage && button('Cancel', async () => { if (await attempt(() => api.del(`/api/invites/${encodeURIComponent(i.id)}`))) dropCache('/api/members'); redraw(); }, { class: 'btn quiet small' }))))],
    ])),
    manage && h('section', { class: 'panel' }, h('h2', null, 'Invite someone'),
      h('form', { class: 'inline' },
        field('Email', input('email', { type: 'email', autocomplete: 'off' })),
        h('div', { class: 'field' }, h('span', { class: 'label' }, 'Role'), roleSelect(ui.role || 'member', (v) => set('role', v), 'Role')),
        h('button', { class: 'btn main', disabled: !!ui.inviting, ...submits(invite) }, 'Make a link')),
      h('p', { class: 'hint' }, `${(ui.role || 'member').replace(/^./, (c) => c.toUpperCase())}: ${roleWords[ui.role || 'member'].toLowerCase()}.`),
      ui.link && h('div', { role: 'status' }, h('p', null, `Send this link to ${ui.link.email}. Gatehouse does not send it for you.`), copyable(ui.link.url))),
    manage && h('section', { class: 'panel' }, h('h2', null, 'Rules for approving'),
      h('label', { class: 'tick' }, h('input', { type: 'checkbox', checked: !!S.me.org.other_approver, onchange: (e) => changeOrg({ other_approver: e.target.checked }) }), h('span', null, 'Someone else has to approve. The person who started a task cannot approve it.')),
      h('label', { class: 'tick' }, h('input', { type: 'checkbox', checked: !!S.me.org.passkey_approvals, onchange: (e) => changeOrg({ passkey_approvals: e.target.checked }) }), h('span', null, 'Every approval needs a passkey, such as a fingerprint or face check.'))));
}

// ---- The record ----

export function record() {
  const q = new URLSearchParams();
  if (ui.rq) q.set('q', ui.rq);
  const path = `/api/record?${q}`;
  const c = fetched(path);
  ui.pages ??= {};
  const older = ui.pages[path] || { entries: [], next: c.data?.next };
  const more = busy('more', async () => {
    const d = await attempt(() => api.get(`/api/record?${q}${q.size ? '&' : ''}before=${encodeURIComponent(older.next)}`));
    if (d) ui.pages[path] = { entries: [...older.entries, ...d.entries], next: d.next };
  });
  let timer;
  return page('The record', 'Who asked, answered, approved and merged. It cannot be edited here by anyone.',
    h('div', { class: 'filters', role: 'search' },
      h('input', { class: 'input', type: 'search', id: 'search', placeholder: 'Find a person or task', 'aria-label': 'Find in the record', oninput: (e) => { const v = e.target.value; clearTimeout(timer); timer = setTimeout(() => set('rq', v.trim()), 250); } }),
      button('Download as a spreadsheet', busy('csv', async () => {
        const b = await attempt(() => api.get('/api/record.csv'));
        if (!b) return;
        const a = document.createElement('a');
        a.href = URL.createObjectURL(b);
        a.download = 'gatehouse-record.csv';
        a.click();
        setTimeout(() => URL.revokeObjectURL(a.href), 10000);
      }), { class: 'btn' })),
    loading(c, (d) => {
      const all = [...d.entries, ...older.entries];
      let day = '';
      return [
        d.intact === false && h('p', { class: 'note bad', role: 'alert' }, 'Someone changed this record outside Gatehouse, so do not rely on it. Compare it with your last download or backup.'),
        !all.length && h('p', { class: 'note' }, ui.rq ? 'Nothing matches that.' : 'Nothing yet. The first question answered or change approved shows up here.'),
        h('ol', { class: 'record' }, all.map((e) => {
          const on = new Date(e.at).toLocaleDateString(undefined, { weekday: 'long', day: 'numeric', month: 'long' });
          const first = on !== day;
          day = on;
          return h('li', { key: e.id }, first && h('h2', null, on),
            h('div', { class: 'entry' }, h('time', { datetime: e.at }, new Date(e.at).toLocaleTimeString(undefined, { hour: '2-digit', minute: '2-digit' })),
              h('div', null, h('p', null, h('strong', null, isMe(e.actor_id) ? 'You' : e.actor || 'Gatehouse'), ` ${e.text}`),
                e.task && h('p', { class: 'dim' }, h('a', { href: `#/task/${encodeURIComponent(e.task)}/at/${encodeURIComponent(e.at)}` }, e.title || 'the task'), e.head && h('code', null, e.head.slice(0, 7))))));
        })),
        older.next && button(ui.more ? 'Loading…' : 'Show older', more),
      ];
    }));
}

// ---- Plan and payment ----

export function plan() {
  const go = (where) => busy('pay', async () => { const r = await attempt(() => api.post(`/api/billing/${where}`)); if (r?.url && /^https:\/\//.test(r.url)) location.href = r.url; });
  return page('Plan', null, loading(fetched('/api/billing'), (b) => [
    b.notice && h('p', { class: `note ${b.state === 'lapsed' || b.state === 'grace' ? 'bad' : ''}` }, b.notice),
    !b.enabled ? h('section', { class: 'panel' }, h('h2', null, 'Free'), h('p', null, 'Payments are not turned on for this Gatehouse, so nothing is limited and nobody is charged.'))
      : h('div', { class: 'plans' },
        h('section', { class: 'panel', 'data-on': b.plan === 'free' }, h('h2', null, 'Free'), h('p', { class: 'price' }, '$0'), h('p', null, 'For one person, on any number of machines.'),
          h('ul', null, h('li', null, 'Every agent, every check'), h('li', null, 'Answer and approve from your phone'), h('li', null, 'The full record')), b.plan === 'free' && b.state !== 'trial' && h('p', { class: 'tag' }, 'You are here')),
        h('section', { class: 'panel', 'data-on': b.plan === 'team' || b.state === 'trial' }, h('h2', null, 'Team'), h('p', { class: 'price' }, `$${b.price_usd}`, h('span', { class: 'dim' }, ' a person, each month')), h('p', null, 'For everyone who starts, answers or approves. People who only look are free.'),
          h('ul', null, h('li', null, 'Sign-in and roles'), h('li', null, 'Someone else has to approve, if you want that'), h('li', null, 'One record for the whole team')),
          h('p', { class: 'dim' }, `${count(b.seats_used, 'person', 'people')} now${b.seats ? `, ${b.seats} paid for` : ''}. ${b.trial_ends && b.state === 'trial' ? `The free trial ends ${when(b.trial_ends)}. ` : ''}${b.period_ends ? `${b.cancelling ? 'Ends' : 'Renews'} ${when(b.period_ends)}.` : ''}`),
          !can('owner') ? h('p', { class: 'hint' }, 'Only an owner can change the plan.') : [b.can_pay && button(`Start the team plan, $${b.price_usd * Math.max(1, b.seats_used)} a month`, go('checkout'), { class: 'btn main', disabled: !!ui.pay }), b.can_manage && button('Cards and invoices', go('portal'), { class: 'btn', disabled: !!ui.pay })])),
    h('p', { class: 'dim' }, 'If a plan ends, only starting new tasks stops. Reading, answering, approving and downloading always work.'),
  ]));
}

// ---- History brought over from other tools ----

const BESIDE = { thinking: 'What it was thinking', tool: 'A step', result: 'What came back', note: 'A note', output: 'Output' };
let typing;
export function history(route) {
  if (route.id) {
    return h('div', { class: 'page' }, h('a', { class: 'back', href: '#/history' }, 'History'), loading(fetched(`/api/history/${encodeURIComponent(route.id)}`), (d) => [
      h('h1', { tabindex: '-1' }, d.title), h('p', { class: 'dim' }, `From ${d.source}, ${when(d.at)}`),
      d.body?.parts > 1 && h('p', { class: 'note' }, `Part ${d.body.part} of ${d.body.parts}. The rest is in the list under the same name.`),
      h('div', { class: 'story' }, (d.body?.messages || []).map((m, i) => (m.who === 'person' || m.who === 'agent'
        ? h('div', { class: m.who === 'person' ? 'said' : 'told', key: i }, h('p', { class: 'who' }, m.who === 'person' ? 'You' : agentName(d.body.agent)), prose(m.text))
        : h('details', { class: 'steps', key: i }, h('summary', null, BESIDE[m.who] || 'More', m.tool && h('span', { class: 'dim' }, ` ${m.tool}`)), h('pre', { tabindex: '0' }, h('code', null, m.text)))))),
      !d.body?.messages && h('pre', null, h('code', null, JSON.stringify(d.body, null, 2)))]));
  }
  const c = fetched(`/api/history?${new URLSearchParams(ui.hq ? { q: ui.hq } : {})}`);
  return page('History', 'Conversations and tasks brought over from the tools you used before.',
    h('div', { class: 'filters', role: 'search' }, h('input', { class: 'input', id: 'search', type: 'search', placeholder: 'Search every word', 'aria-label': 'Search history', oninput: (e) => { const v = e.target.value; clearTimeout(typing); typing = setTimeout(() => set('hq', v.trim()), 250); } })),
    loading(c, (d) => (d.items.length ? [
      h('p', { class: 'dim', role: 'status' }, count(d.total ?? d.items.length, 'result')),
      d.left_out > 0 && h('p', { class: 'note bad' }, `${count(d.left_out, 'item')} did not fit and ${d.left_out === 1 ? 'is' : 'are'} not here.`),
      h('div', { class: 'rows' }, d.items.map((i) => h('a', { class: 'item', 'data-nav': true, key: i.id, href: `#/history/${encodeURIComponent(i.id)}` }, h('strong', null, i.title), i.snippet && h('p', { class: 'dim' }, i.snippet), h('p', { class: 'dim' }, `${i.source}, ${ago(i.at)}`)))),
      d.next && button('Show older', busy('hmore', async () => { const n = await attempt(() => api.get(`/api/history?${new URLSearchParams({ ...(ui.hq && { q: ui.hq }), before: d.next })}`)); if (n) { d.items.push(...n.items); d.next = n.next; } }))]
      : ui.hq ? h('p', { class: 'note' }, 'Nothing matches that.')
        : h('section', { class: 'panel' }, h('h2', null, 'Moving from another tool?'), h('p', null, 'Run this on the machine where you used it. It looks for what is there and shows you a list before it brings anything over.'), copyable('gatehouse import')))));
}
