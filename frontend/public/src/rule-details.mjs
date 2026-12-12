import { box, button, element, status, failure } from './dom.mjs';
import { canBacktest, describeValue, operators } from './conditions.mjs';
import { history } from './history.mjs';

function operand(value) {
    if ('price' in value) return element('strong', '', 'Price');
    if ('field' in value) return box('operand', element('small', 'muted', 'Fundamental field'), element('code', '', value.field));
    if ('value' in value) return element('code', '', value.value);
    const { name, ...parameters } = value.indicator;
    const list = element('dl', 'indicator-params');
    for (const [key, param] of Object.entries(parameters)) {
        list.append(element('dt', 'muted', key.replaceAll('_', ' ')), element('dd', '', describeValue(param)));
    }
    return box('operand', element('strong', '', name.toUpperCase()), list);
}

function conditionTree(node) {
    if (node.news) return element('strong', 'clause', 'Fresh news');
    const children = node.all || node.any;
    if (children) {
        const group = element('section', 'group stack');
        group.append(box('line', element('strong', 'chip', node.all ? 'AND' : 'OR'),
            element('span', 'muted', node.all ? 'All conditions' : 'Any condition')));
        for (const child of children) group.append(conditionTree(child));
        return group;
    }
    return box('clause', operand(node.left), element('strong', 'operator', operators[node.op]), operand(node.right));
}

export function ruleDetails(rule, api, onBack, onDeleted, busy) {
    const back = button('← Back to rules', '', onBack);
    const message = status();
    const remove = button('Delete rule', 'danger', async () => {
        if (!confirm('Delete “' + rule.name + '”? This cannot be undone.')) return;
        busy(true);
        remove.disabled = back.disabled = true;
        message.className = 'muted';
        message.textContent = 'Deleting…';
        try {
            await api.remove(rule.rule_id);
            onDeleted();
        } catch (error) {
            failure(message, error);
        } finally {
            busy(false);
            remove.disabled = back.disabled = false;
        }
    });
    const panel = element('article', 'panel stack rule-detail');
    panel.append(element('h1', '', rule.name), element('small', 'muted', 'Rule ID · ' + rule.rule_id),
        element('strong', '', rule.mode === 'news' ? 'Press releases · Every 10 minutes' : rule.mode === 'daily' ? 'Daily · On closed candles' : 'Realtime · On each tick'),
        element('h2', '', 'Instruments'),
        box('line', ...rule.symbols.map(symbol => element('code', 'chip', symbol))),
        element('h2', '', 'Conditions'), conditionTree(rule.condition));
    if (rule.mode === 'news') {
        panel.append(element('p', 'muted', 'One alert per publication across all selected instruments. Only releases published after creation qualify.'));
        panel.append(box('line end', message, remove));
        return box('stack', box('line', back), panel);
    }
    panel.append(element('h2', '', 'Daily backtest'));
    if (canBacktest(rule)) {
        panel.append(element('p', 'muted', 'Tests closed daily candles without changing alert history. Fundamental fields use current values throughout the window.'), history(api, rule));
    } else {
        panel.append(element('p', 'muted', 'Backtests require market symbols and conditions using prices, numbers, fundamental fields or 1day indicators.'));
    }
    panel.append(box('line end', message, remove));
    return box('stack', box('line', back), panel);
}
