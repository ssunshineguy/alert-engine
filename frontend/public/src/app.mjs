import { ruleDetails } from './rule-details.mjs';
import { calculations } from '/features.mjs';
import { client, login } from './api.mjs';
import { box, button, element, field, input, select, status, failure } from './dom.mjs';
import { mountMarketAnimation } from './market.mjs';
import { describe } from './conditions.mjs';
import { builder } from './builder.mjs';
import { history } from './history.mjs';

const byId = id => document.getElementById(id);
const signin = byId('ae-signin');
const workspace = byId('workspace');
const form = byId('loginForm');
const user = byId('user');
const notice = byId('notice');
let page;

mountMarketAnimation(signin);
byId('alerts').hidden = !calculations;
if (!calculations) {
    document.querySelector('.ae-lead').textContent = 'Create and manage trading rules for one or more instruments.';
}

function busy(pending) {
    for (const id of ['rules', 'create', 'alerts', 'leave']) byId(id).disabled = pending;
}

function open(tab, message = '') {
    page?.abort();
    page = new AbortController();
    const api = client(user.textContent, page.signal);
    const view = box('stack');
    byId('view').replaceChildren(view);
    notice.textContent = message;
    for (const id of ['rules', 'alerts']) byId(id).setAttribute('aria-pressed', String(tab === id));
    byId('create').hidden = tab === 'create';
    if (tab === 'create') {
        builder(view, api, () => open('rules', 'Rule saved.'), () => open('rules'), busy);
    } else if (tab === 'alerts') {
        view.append(element('h1', '', 'Live alerts'), box('panel', history(api)));
    } else {
        showRules(view, api);
    }
}

function ruleCard(rule, api, view) {
    const card = button('', 'panel stack rule-card', () => {
        const list = [...view.childNodes];
        const scroll = window.scrollY;
        const back = () => {
            view.replaceChildren(...list);
            card.focus({ preventScroll: true });
            window.scrollTo(0, scroll);
        };
        const detail = ruleDetails(rule, api, calculations, back, () => open('rules', 'Rule deleted.'), busy);
        notice.textContent = '';
        view.replaceChildren(detail);
        const title = detail.querySelector('h1');
        title.tabIndex = -1;
        title.focus({ preventScroll: true });
        window.scrollTo(0, 0);
    });
    card.setAttribute('aria-label', 'View rule ' + rule.name);
    const heading = element('span', 'line spread');
    heading.append(element('strong', 'rule-title', rule.name), element('span', 'open-rule', 'View rule →'));
    const symbols = element('span', 'line');
    for (const symbol of rule.symbols) symbols.append(element('code', 'chip', symbol));
    card.append(heading, symbols, element('span', 'summary', describe(rule.condition)));
    return card;
}

function ruleList(rules, api, view) {
    const search = input('Rule name or symbol');
    search.type = 'search';
    const symbols = [...new Set(rules.flatMap(rule => rule.symbols))].sort();
    const instrument = select([['', 'All instruments'], ...symbols.map(symbol => [symbol, symbol])]);
    const reset = button('Clear filters', '', () => {
        search.value = '';
        instrument.value = '';
        filter();
        search.focus();
    });
    const count = status();
    const cards = rules.map(rule => ruleCard(rule, api, view));
    function filter() {
        const query = search.value.trim().toLowerCase();
        let visible = 0;
        rules.forEach((rule, index) => {
            const matches = (!instrument.value || rule.symbols.includes(instrument.value))
                && (!query || rule.name.toLowerCase().includes(query)
                    || rule.symbols.some(symbol => symbol.toLowerCase().includes(query)));
            cards[index].hidden = !matches;
            if (matches) visible++;
        });
        reset.disabled = !search.value && !instrument.value;
        count.textContent = visible
            ? 'Showing ' + visible + ' of ' + rules.length + (rules.length === 1 ? ' rule' : ' rules')
            : 'No matching rules. Try another name or clear the filters.';
    }
    search.oninput = instrument.onchange = filter;
    filter();
    return box('stack', box('rule-filters', field('Search rules', search),
        field('Instrument', instrument), reset), count, ...cards);
}

async function showRules(view, api) {
    const message = status('Loading rules…');
    view.append(element('h1', '', calculations ? 'Active rules' : 'Saved rules'), message);
    try {
        const { rules } = await api.rules();
        message.textContent = rules.length
            ? (calculations ? 'A rule can fire again after its condition becomes false.' : 'Rules are saved. Backtests and live alerts are not available yet.')
            : 'No active rules. Choose New rule to set up your first alert.';
        if (rules.length) view.append(ruleList(rules, api, view));
    } catch (error) {
        failure(message, error);
        view.append(button('Retry', '', () => open('rules')));
    }
}

const loginKey = 'alert-engine.user-id';

function enterWorkspace(id) {
    user.textContent = id;
    open('rules');
    signin.hidden = true;
    workspace.hidden = false;
    byId('rules').focus();
}

form.onsubmit = async event => {
    event.preventDefault();
    const input = byId('login');
    if (input.disabled) return;
    const message = form.querySelector('.ae-error');
    const direct = event.submitter?.name === 'direct';
    const controls = form.querySelectorAll('input, button');
    controls.forEach(control => control.disabled = true);
    message.textContent = 'Opening workspace…';
    try {
        const id = direct ? input.value : (await login(input.value, new AbortController().signal)).user_id;
        enterWorkspace(id);
        message.textContent = '';
        try {
            localStorage.setItem(loginKey, id);
        } catch {
            notice.textContent = 'Browser storage unavailable. This login will not be remembered.';
        }
    } catch (error) {
        message.textContent = error.message;
    } finally {
        controls.forEach(control => control.disabled = false);
    }
};

for (const tab of ['rules', 'alerts', 'create']) byId(tab).onclick = () => open(tab);
byId('leave').onclick = () => {
    page.abort();
    byId('view').replaceChildren();
    workspace.hidden = true;
    user.textContent = '';
    signin.hidden = false;
    byId('login').value = '';
    byId('login').focus();
    try {
        localStorage.removeItem(loginKey);
    } catch {
        form.querySelector('.ae-error').textContent = 'Browser storage unavailable. Could not clear the saved login.';
    }
};

try {
    const saved = localStorage.getItem(loginKey);
    if (saved?.trim() && saved !== '.' && saved !== '..') enterWorkspace(saved);
} catch {
    form.querySelector('.ae-error').textContent = 'Could not restore the saved login. Enter your login to continue.';
}
