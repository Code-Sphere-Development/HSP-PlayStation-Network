// @ts-nocheck -- plain browser JS served as-is by the core
// psn-page: the PlayStation Network accounts of this system (list, choose
// friends, remove) and, inside the "Gerät hinzufügen" dialog, the sign-in with
// the NPSSO value (psn-add-page). The plugin (store.go, psn.go) stays
// authoritative. DOM is built with createElement/textContent only.
const PLUGIN_ID = 'psn';
const REFRESH_MS = 5000;

// --- texts ---------------------------------------------------------------------
// Inside the sandbox frame of market plugins the page has an opaque origin: it
// cannot fetch /api and cannot submit forms. Texts therefore come from
// window.smarthome.t (the bridge knows the plugin's translations); only
// outside the sandbox the config-schema endpoint is the fallback.

let texts = {};

async function loadTexts() {
  if (window.origin === 'null') return; // sandboxed: no fetch of /api possible
  try {
    const res = await fetch(`/api/v1/admin/plugins/${PLUGIN_ID}/config-schema`, { credentials: 'same-origin' });
    if (!res.ok) return;
    const tr = (await res.json()).translations || {};
    const lang = (document.documentElement.lang || 'de').slice(0, 2);
    texts = { ...(tr.de || {}), ...(tr[lang] || {}) };
  } catch {
    texts = {};
  }
}

/** The text for key, or undefined if neither the bridge nor the fallback knows it. */
function lookup(key) {
  const t = window.smarthome && window.smarthome.t;
  if (typeof t === 'function') {
    const v = t(key);
    if (typeof v === 'string' && v !== '' && v !== key) return v;
  }
  return texts[key];
}

function tr(key, params) {
  let msg = lookup(key);
  if (msg === undefined) msg = key;
  if (params) msg = msg.replace(/\{(\w+)\}/g, (whole, name) => (name in params ? String(params[name]) : whole));
  return msg;
}

const call = (action, payload) => window.smarthome.pluginAction(PLUGIN_ID, action, payload || {});

/** The plugin's own error code ("plugin_duplicate" -> "duplicate"). */
function errorCode(e) {
  const code = e && e.code ? String(e.code) : '';
  return code.startsWith('plugin_') ? code.slice('plugin_'.length) : code;
}

function errorText(e) {
  const code = errorCode(e);
  const known = code ? lookup(`psn.err.${code}`) : undefined;
  if (known !== undefined) return known;
  return e && e.message ? e.message : String(e);
}

// --- DOM -----------------------------------------------------------------------

function el(tag, props = {}, ...children) {
  const node = document.createElement(tag);
  Object.assign(node, props);
  node.append(...children);
  return node;
}

function button(label, onClick, className = '') {
  const b = el('button', { type: 'button', textContent: label, className });
  b.addEventListener('click', onClick);
  return b;
}

const style = `
  :host { display: block; padding: 1rem; font-family: inherit; }
  h2 { margin: 0 0 .75rem; font-size: 1.25rem; }
  h3 { margin: 1rem 0 .5rem; font-size: 1rem; }

  section { border: 1px solid var(--color-border, #8884); border-radius: .5rem; padding: .75rem; margin-block: .75rem; }
  .row { display: flex; flex-wrap: wrap; gap: .5rem; align-items: center; }
  .meta { color: var(--color-text-muted, #888); font-size: .85rem; }
  .error { color: var(--color-problem, #c00); }
  .ok { color: var(--color-accent, #080); }
  .notice { border: 1px solid var(--color-warn, #b80); border-radius: .5rem; padding: .6rem .75rem; background: color-mix(in srgb, var(--color-warn, #b80) 15%, transparent); }
  .table-wrap { overflow-x: auto; }
  table { border-collapse: collapse; width: 100%; }
  th, td { text-align: left; padding: .35rem .6rem; border-bottom: 1px solid var(--color-border, #8883); white-space: nowrap; }
  td.actions { display: flex; gap: .5rem; align-items: center; }
  details { margin-block: .75rem; }
  summary { cursor: pointer; font-weight: 600; margin-bottom: .5rem; }
  label.field { display: grid; gap: .35rem; margin-block: .6rem; max-width: 28rem; }
  label.check { display: flex; gap: .5rem; align-items: center; padding: .2rem 0; }
  ul.friends { list-style: none; margin: .5rem 0; padding: 0; max-height: 18rem; overflow-y: auto; }
  .link { display: flex; flex-wrap: wrap; gap: .5rem; align-items: center; }
  .url { word-break: break-all; user-select: all; }
  /* Same look as the app's controls: the theme tokens reach into the shadow DOM. */
  input, select {
    font: inherit; padding: var(--space-2, .5rem) var(--space-3, .75rem); min-height: var(--control-height, 2.5rem); box-sizing: border-box;
    border-radius: var(--radius-m, .625rem); border: 1px solid var(--color-border, #8884);
    background: var(--color-surface-raised, #fff); color: var(--color-text, inherit); max-width: 100%;
  }
  input[aria-invalid="true"] { border-color: var(--color-problem, #c00); }
  input:focus-visible, select:focus-visible { outline: 2px solid var(--color-accent, #0c625c); outline-offset: 1px; }
  button {
    font: inherit; font-weight: 600; cursor: pointer; padding: var(--space-1, .25rem) var(--space-3, .75rem); min-height: 2rem;
    border-radius: var(--radius-m, .625rem); border: 1px solid var(--color-border, #8884);
    background: var(--color-surface-raised, #fff); color: var(--color-text, inherit);
  }
  button:hover:not(:disabled) { border-color: color-mix(in srgb, var(--color-text, #000) 30%, var(--color-border, #8884)); }
  button:focus-visible { outline: 2px solid var(--color-accent, #0c625c); outline-offset: 2px; }
  button:disabled { opacity: .55; cursor: default; }
  button.primary, button.danger { min-height: var(--control-height, 2.5rem); padding-inline: var(--space-4, 1rem); border-color: transparent; }
  button.primary { background: var(--color-accent, #0c625c); color: var(--color-accent-text, #fff); }
  button.danger { background: var(--color-problem, #c0392b); color: #fff; }
`;


const NPSSO_RE = /^[A-Za-z0-9]{20,128}$/;
const NPSSO_URL = 'https://ca.account.sony.com/api/v1/ssocookie';

/** The NPSSO value from the bare value or the JSON of the ssocookie page, or null. */
export function normalizeNPSSO(input) {
  let s = String(input).trim();
  if (s.startsWith('{')) {
    try { s = String(JSON.parse(s).npsso || ''); } catch { return null; }
  }
  s = s.trim().replace(/^["']+|["']+$/g, '');
  return NPSSO_RE.test(s) ? s : null;
}

const collator = new Intl.Collator(undefined, { sensitivity: 'base', numeric: true });

/** Sorted by name (case-insensitive, natural numbers), then account ID. */
function sortedByName(list) {
  return [...list].sort((a, b) => collator.compare(a.name, b.name) || (a.account_id < b.account_id ? -1 : a.account_id > b.account_id ? 1 : 0));
}

function messageNodes(message) {
  if (!message) return [];
  return [el('p', { className: message.kind, role: message.kind === 'error' ? 'alert' : 'status', textContent: message.text })];
}

class PsnPage extends HTMLElement {
  data = null; // {accounts, max_friends}
  message = null; // {kind: 'error' | 'ok', text}
  confirmId = null; // account waiting for the removal confirmation
  picker = null; // {id, name, items: Map, selected: Set, loading, max}

  async connectedCallback() {
    this.attachShadow({ mode: 'open' });
    await loadTexts();
    await this.refresh();
    this.timer = setInterval(() => this.refresh(true), REFRESH_MS);
  }

  disconnectedCallback() {
    clearInterval(this.timer);
  }

  async refresh(quiet = false) {
    try {
      this.data = await call('list');
      if (!quiet) this.message = this.message && this.message.kind === 'ok' ? this.message : null;
    } catch (e) {
      if (!quiet) this.message = { kind: 'error', text: `${tr('psn.ui.error')}: ${errorText(e)}` };
    }
    this.render();
  }

  render() {
    const parts = [el('style', { textContent: style }), ...messageNodes(this.message)];
    parts.push(el('p', { className: 'meta', textContent: tr('psn.ui.unofficial') }));
    if (this.data) parts.push(this.table(sortedByName(this.data.accounts)));
    if (this.picker) parts.push(this.pickerNode());
    parts.push(el('p', {}, button(tr('psn.ui.refresh'), () => this.refresh())));
    this.shadowRoot.replaceChildren(...parts);
  }

  table(list) {
    if (list.length === 0) return el('p', { className: 'meta', textContent: tr('psn.ui.empty') });
    const th = (k) => el('th', { textContent: tr(k) });
    const rows = list.map((a) => {
      const status = el('td', { textContent: tr(`psn.ui.status.${a.status}`) });
      if (a.status === 'login_required') status.append(el('br'), el('span', { className: 'meta', textContent: tr('psn.ui.relogin') }));
      return el('tr', {}, el('td', { textContent: a.name }), status, el('td', { textContent: String(a.friends) }),
        el('td', { className: 'actions' }, ...this.actionsOf(a)));
    });
    return el('div', { className: 'table-wrap' }, el('table', {},
      el('thead', {}, el('tr', {}, th('psn.ui.col.name'), th('psn.ui.col.status'), th('psn.ui.col.friends'), el('th'))),
      el('tbody', {}, ...rows)));
  }

  actionsOf(a) {
    if (this.confirmId === a.account_id) {
      return [el('span', { textContent: tr('psn.ui.remove_confirm', { name: a.name }) }),
        button(tr('psn.ui.remove_yes'), () => this.remove(a), 'danger'),
        button(tr('psn.ui.remove_no'), () => { this.confirmId = null; this.render(); })];
    }
    const out = [];
    if (a.status !== 'login_required') out.push(button(tr('psn.ui.friends_btn'), () => this.openPicker(a)));
    out.push(button(tr('psn.ui.remove'), () => { this.confirmId = a.account_id; this.render(); }));
    return out;
  }

  async remove(a) {
    this.confirmId = null;
    this.message = null;
    if (this.picker && this.picker.id === a.account_id) this.picker = null;
    try {
      await call('remove', { account_id: a.account_id });
      this.message = { kind: 'ok', text: tr('psn.ui.removed', { name: a.name }) };
    } catch (e) {
      this.message = { kind: 'error', text: errorText(e) };
    }
    await this.refresh(true);
  }

  // --- friends: loaded page by page, then chosen with checkboxes ------------

  async openPicker(a) {
    this.message = null;
    const max = (this.data && this.data.max_friends) || 30;
    const p = { id: a.account_id, name: a.name, items: new Map(), selected: new Set(), loading: true, max, token: Symbol() };
    this.picker = p;
    this.render();
    try {
      let offset = 0;
      for (let page = 0; page < 40 && offset !== null; page++) {
        const res = await call('friends', { account_id: a.account_id, offset });
        if (this.picker !== p) return; // closed or replaced meanwhile
        for (const f of res.friends) {
          p.items.set(f.account_id, f);
          if (f.tracked) p.selected.add(f.account_id);
        }
        offset = res.next_offset === null || res.next_offset === undefined ? null : res.next_offset;
        this.render();
      }
    } catch (e) {
      if (this.picker !== p) return;
      this.message = { kind: 'error', text: errorText(e) };
      this.picker = null;
      this.render();
      return;
    }
    p.loading = false;
    this.render();
  }

  pickerNode() {
    const p = this.picker;
    const items = sortedByName([...p.items.values()].map((f) => ({ ...f })));
    const parts = [el('h3', { textContent: tr('psn.ui.friends_title', { name: p.name }) }),
      el('p', { className: 'meta', textContent: tr('psn.ui.friends_intro', { max: p.max }) })];
    if (p.loading) parts.push(el('p', { className: 'meta', role: 'status', textContent: tr('psn.ui.friends_loading', { n: p.items.size }) }));
    else if (items.length === 0) parts.push(el('p', { className: 'meta', textContent: tr('psn.ui.friends_none') }));
    const list = el('ul', { className: 'friends' });
    for (const f of items) {
      const box = el('input', { type: 'checkbox', checked: p.selected.has(f.account_id) });
      box.addEventListener('change', () => {
        if (box.checked && p.selected.size >= p.max) { box.checked = false; return; }
        if (box.checked) p.selected.add(f.account_id); else p.selected.delete(f.account_id);
        this.render();
      });
      list.append(el('li', {}, el('label', { className: 'check' }, box, el('span', { textContent: f.name }))));
    }
    parts.push(list);
    parts.push(el('p', { className: 'meta', textContent: tr('psn.ui.friends_selected', { n: p.selected.size, max: p.max }) }));
    const save = button(tr('psn.ui.friends_save'), () => this.savePicker(), 'primary');
    save.disabled = p.loading;
    parts.push(el('div', { className: 'row' }, save, button(tr('psn.ui.friends_close'), () => { this.picker = null; this.render(); })));
    return el('section', {}, ...parts);
  }

  async savePicker() {
    const p = this.picker;
    const friends = [...p.selected].map((id) => ({ account_id: id, name: p.items.get(id).name }));
    try {
      await call('set_friends', { account_id: p.id, friends });
      this.message = { kind: 'ok', text: tr('psn.ui.friends_saved') };
      this.picker = null;
    } catch (e) {
      this.message = { kind: 'error', text: errorText(e) };
    }
    await this.refresh(true);
  }
}

if (!customElements.get('psn-page')) customElements.define('psn-page', PsnPage);

/**
 * The "Gerät hinzufügen" dialog: the NPSSO value of the PlayStation sign-in.
 * No <form>: the sandbox frame does not allow submitting, so the button and
 * Enter call submit() directly. The value is sent to the plugin once and
 * cleared from the field.
 */
class PsnAddPage extends HTMLElement {
  value = '';
  shown = null; // error text of the field
  busy = false;
  message = null;
  input = null;

  async connectedCallback() {
    this.attachShadow({ mode: 'open' });
    await loadTexts();
    this.render();
  }

  render() {
    const input = el('input', { id: 'f-npsso', type: 'password', value: this.value, autocomplete: 'off', spellcheck: false, maxLength: 400 });
    input.disabled = this.busy;
    if (this.shown) input.setAttribute('aria-invalid', 'true');
    input.addEventListener('input', () => {
      this.value = input.value;
      this.shown = this.value.trim() === '' || normalizeNPSSO(this.value) !== null ? null : tr('psn.val.npsso');
      input.toggleAttribute('aria-invalid', this.shown !== null);
      let note = input.parentNode.querySelector('.error');
      if (this.shown) {
        if (!note) { note = el('span', { className: 'error', role: 'alert' }); input.parentNode.append(note); }
        note.textContent = this.shown;
      } else if (note) note.remove();
    });
    input.addEventListener('keydown', (ev) => {
      if (ev.key === 'Enter') { ev.preventDefault(); this.submit(); }
    });
    this.input = input;
    const kids = [el('span', { className: 'meta', textContent: tr('psn.add.npsso') }), input];
    if (this.shown) kids.push(el('span', { className: 'error', role: 'alert', textContent: this.shown }));
    const submit = button(tr(this.busy ? 'psn.add.busy' : 'psn.add.submit'), () => this.submit(), 'primary');
    submit.disabled = this.busy;
    const canOpen = typeof (window.smarthome && window.smarthome.openExternal) === 'function';
    const openBtn = canOpen ? button(tr('psn.add.open'), () => this.openLink()) : null;
    const url = el('code', { className: 'url', textContent: NPSSO_URL });
    const link = el('span', { className: 'link' }, ...(openBtn ? [openBtn] : []), url);
    this.shadowRoot.replaceChildren(el('style', { textContent: style }), ...messageNodes(this.message),
      el('p', { className: 'meta', textContent: tr('psn.add.intro') }),
      el('p', { className: 'meta', textContent: tr('psn.ui.unofficial') }),
      el('p', { textContent: tr('psn.add.step1') }),
      el('p', {}, el('span', { textContent: tr('psn.add.step2') }), el('br'), link),
      el('p', { textContent: tr('psn.add.step3') }),
      el('label', { className: 'field', htmlFor: 'f-npsso' }, ...kids),
      el('div', { className: 'row' }, submit));
  }

  /** Opens the NPSSO page (the platform asks for confirmation); the URL stays visible to copy. */
  async openLink() {
    try {
      await window.smarthome.openExternal(NPSSO_URL);
      this.message = null;
    } catch (e) {
      const m = e && e.message ? String(e.message) : '';
      const key = m === 'gesture_required' || m === 'rate_limited' ? `psn.err.${m}` : 'psn.err.open_failed';
      this.message = { kind: 'error', text: tr(key) };
    }
    this.render();
  }

  async submit() {
    if (this.busy) return;
    this.message = null;
    const npsso = normalizeNPSSO(this.value);
    if (npsso === null) {
      this.shown = tr('psn.val.npsso');
      this.message = { kind: 'error', text: tr('psn.add.fix') };
      this.render();
      return;
    }
    this.shown = null;
    this.busy = true;
    this.render();
    try {
      const added = await call('add', { npsso });
      this.message = { kind: 'ok', text: tr(added.updated ? 'psn.add.success_updated' : 'psn.add.success', { name: added.name }) };
      this.value = ''; // the value is not needed any more
    } catch (e) {
      this.message = { kind: 'error', text: errorText(e) };
    }
    this.busy = false;
    this.render();
  }
}

if (!customElements.get('psn-add-page')) customElements.define('psn-add-page', PsnAddPage);
