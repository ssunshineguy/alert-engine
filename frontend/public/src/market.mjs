const rotations = {
    BTC: [['₹', 'INR'], ['¥', 'JPY']],
    EUR: [['Fr', 'CHF'], ['♦', 'ETH'], ['₩', 'KRW']],
    AAPL: [['C$', 'CAD'], ['A$', 'AUD']],
    USD: [['£', 'GBP'], ['R$', 'BRL']],
};

export function mountMarketAnimation(root) {
    for (const market of root.querySelectorAll('.ae-market')) {
        const motion = market.querySelector('.ae-motion');
        motion.addEventListener('click', () => {
            const paused = market.toggleAttribute('data-paused');
            motion.setAttribute('aria-pressed', String(paused));
            motion.setAttribute('aria-label', paused ? 'Resume market animation' : 'Pause market animation');
            motion.firstElementChild.textContent = paused ? '▷' : 'Ⅱ';
        });

        for (const drop of market.querySelectorAll('.ae-drop')) {
            const original = drop.querySelector('b');
            const code = drop.querySelector('small');
            const initialCode = code.textContent;
            const symbols = rotations[initialCode];
            let index = 0;
            const alternative = document.createElement('b');
            alternative.hidden = true;
            original.after(alternative);

            drop.addEventListener('animationiteration', (event) => {
                if (event.target !== drop || event.animationName !== 'ae-fall') {
                    return;
                }
                index = (index + 1) % (symbols.length + 1);
                const item = index > 0 ? symbols[index - 1] : null;
                original.hidden = Boolean(item);
                alternative.hidden = !item;
                alternative.textContent = item?.[0] ?? '';
                code.textContent = item?.[1] ?? initialCode;
            });
        }
    }
}
