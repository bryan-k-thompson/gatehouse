// The words people read.
import { isMe, ownRule, pressed } from './store.js';

export const PRODUCT = 'Gatehouse';

const AGENTS = { claude: 'Claude', codex: 'Codex', gemini: 'Gemini', grok: 'Grok', demo: 'Demo agent', command: 'Your own agent' };
export const agentName = (n) => AGENTS[n] || n || 'The agent';

export const count = (n, one, many) => `${n.toLocaleString()} ${n === 1 ? one : many || one + 's'}`;
export const size = (n) => (n < 1e6 ? `${Math.max(1, Math.round(n / 1e3))} KB` : n < 1e9 ? `${Math.round(n / 1e6).toLocaleString()} MB` : `${(n / 1e9).toFixed(1)} GB`);
const NUMBERS = ['No', 'One', 'Two', 'Three', 'Four', 'Five', 'Six', 'Seven', 'Eight', 'Nine'];
export const numberWord = (n) => NUMBERS[n] || n.toLocaleString();

export function ago(at) {
  const s = (Date.now() - new Date(at)) / 1000;
  if (!Number.isFinite(s)) return '';
  if (s < 50) return 'just now';
  if (s < 3600) return `${Math.max(1, Math.round(s / 60))} min ago`;
  if (s < 86400) return `${Math.round(s / 3600)} h ago`;
  if (s < 86400 * 7) return count(Math.round(s / 86400), 'day') + ' ago';
  return new Date(at).toLocaleDateString(undefined, { day: 'numeric', month: 'short', year: s > 86400 * 300 ? 'numeric' : undefined });
}
export const when = (at) => new Date(at).toLocaleString(undefined, { day: 'numeric', month: 'short', hour: '2-digit', minute: '2-digit' });
export const clock = (at) => new Date(at).toLocaleTimeString(undefined, { hour: '2-digit', minute: '2-digit' });
export const until = (at) => {
  const m = Math.round((new Date(at) - Date.now()) / 60000);
  return m < 1 ? 'runs out in under a minute' : m < 90 ? `works for ${count(m, 'more minute')}` : `works until ${when(at)}`;
};
export const since = (at) => {
  const m = Math.max(1, Math.round((Date.now() - new Date(at)) / 60000));
  return m < 90 ? count(m, 'minute') : m < 60 * 36 ? count(Math.round(m / 60), 'hour') : count(Math.round(m / 1440), 'day');
};
export const seconds = (s) => (s < 60 ? `${s < 10 ? Number(s).toFixed(1) : Math.round(s)} s` : `${Math.floor(s / 60)} min ${Math.round(s % 60)} s`);
export const money = (n) => (n < 0.01 ? 'under $0.01' : `$${n.toFixed(2)}`);
const listed = (l) => (l.length < 2 ? l.join('') : `${l.slice(0, -1).join(', ')} and ${l[l.length - 1]}`);

// What a task cost, and what that figure leaves out: not every agent says what its work costs.
export function costOf(t, events) {
  const by = {};
  for (const e of events) {
    if (e.kind !== 'agent.usage' || !(e.data?.input_tokens + e.data?.output_tokens + e.data?.usd > 0)) continue;
    by[e.actor?.id || t.agent] = (by[e.actor?.id || t.agent] || 0) + (e.data.usd || 0);
  }
  const names = (priced) => Object.keys(by).filter((k) => (by[k] > 0) === priced);
  const silent = names(false).map(agentName);
  const usd = t.usage?.usd || 0;
  if (!usd && !silent.length) return null;
  return {
    sum: usd ? money(usd) : 'Not known',
    notes: [silent.length > 0 && `${usd ? 'Without ' : ''}${listed(silent)}${usd ? ', which' : ''} ${silent.length > 1 ? 'do' : 'does'} not say what ${silent.length > 1 ? 'their' : 'its'} work costs.`,
      usd > 0 && names(true).includes('claude') && 'This is the pay-as-you-go price. On a Claude plan, the work counts towards your plan’s limits instead.'].filter(Boolean),
  };
}

// The start of something long, for a label or a line in a list.
export const brief = (s) => { const l = (s || '').trim().split('\n')[0]; return l.length > 160 ? `${l.slice(0, 160)}…` : l; };
export const short = (h) => (h || '').slice(0, 7);

export function stateLine(t) {
  const a = agentName(t.agent);
  if (t.hunt && t.state === 'working') {
    const n = (s) => t.hunt.bugs.filter((b) => s.includes(b.state)).length;
    return n(['proven', 'likely']) ? `${count(n(['proven', 'likely']), 'bug')} so far` : n(['new']) ? `Checking ${count(n(['new']), 'find')}` : 'Looking for bugs';
  }
  switch (t.state) {
    case 'queued': return t.reason || 'Starting soon';
    case 'working': return t.last_text || `${a} is getting started`;
    case 'waiting': return `${a} has a question`;
    case 'checking': return "Running the project's checks";
    case 'review': return 'A second agent is reading the change';
    case 'ready': return t.can_approve ? 'Ready for your approval' : pressed(t) ? 'Approved, and not merged yet' : ownRule(t) ? 'Waiting for someone else to approve' : t.blockers?.length ? 'Needs a decision' : 'Ready for someone to approve';
    case 'merging': return t.reason || `Merging into ${t.base || 'the main branch'}`;
    case 'merged': return `Merged into ${t.merge?.base || t.base || 'the main branch'}${t.approval?.user ? `, approved by ${isMe(t.approval.user_id) ? 'you' : t.approval.user}` : ''}`;
    case 'failed': return t.reason || `${a} could not finish`;
    case 'found': return t.reason || 'The hunt has ended';
    case 'stopped': return t.reason || 'Stopped';
    default: return t.state;
  }
}

export const stateWord = {
  queued: 'Starting', working: 'Working', waiting: 'Question', checking: 'Checking', review: 'Second look',
  ready: 'Approval', merging: 'Merging', merged: 'Merged', found: 'Hunt ended', failed: 'Could not finish', stopped: 'Stopped',
};

export const roleWords = {
  owner: 'Can do everything, including the plan and payment',
  admin: 'Can also manage people and machines',
  member: 'Can start tasks, answer agents and approve',
  viewer: 'Can look, and change nothing',
};
