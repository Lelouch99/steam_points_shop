// Play-on-request, image states and the phone filter sheet. Everything else is plain HTML and htmx.
(() => {
  const reducedMotion = matchMedia('(prefers-reduced-motion: reduce)').matches;
  document.documentElement.classList.add('js');

  // Animated files are 0.4 to 5 MB each, so they are fetched only on hover, keyboard focus or the play button.
  function play(card, on) {
    const img = card.querySelector('img.m');
    const { anim, webm, still } = img?.dataset ?? {};
    if (!anim && !webm) return;
    const done = () => card.classList.remove('loading');
    card.classList.toggle('playing', on);
    card.classList.toggle('loading', on);
    card.querySelector('.play')?.setAttribute('aria-pressed', on);
    if (webm) { // the video exists only while it plays; the still stays underneath
      card.querySelector('video')?.remove();
      if (on) {
        const video = Object.assign(document.createElement('video'), { className: 'm', muted: true, loop: true, playsInline: true, src: webm });
        video.setAttribute('aria-label', img.alt);
        img.after(video);
        video.play().then(done, () => { if (video.isConnected) stop(card); });
      }
    } else { img.onload = on ? done : null; img.src = on ? anim : still; }
  }
  function stop(card) { card.dataset.pin = ''; if (card.classList.contains('playing')) play(card, false); }

  // The phone filter sheet covers the results, so they are out of reach while it is open.
  const sheetOpen = () => document.body.classList.contains('sheet');
  function markSheet() {
    document.getElementById('fbtn').setAttribute('aria-expanded', sheetOpen());
    for (const el of document.querySelectorAll('main, footer')) el.inert = sheetOpen();
  }
  function setSheet(open) {
    document.body.classList.toggle('sheet', open);
    markSheet();
    document.querySelector(open ? 'aside' : '#fbtn').focus();
  }
  document.addEventListener('keydown', e => { if (e.key === 'Escape' && sheetOpen()) setSheet(false); });
  // a wide window has no sheet, and no button to close it with
  matchMedia('(max-width: 800px)').addEventListener('change', () => { if (sheetOpen()) setSheet(false); });

  document.addEventListener('click', e => {
    const button = e.target.closest('[data-play]');
    if (button) { // the play button pins the animation on, for touch and for reduced motion
      const card = button.closest('.card');
      card.dataset.pin = card.dataset.pin ? '' : '1';
      play(card, !!card.dataset.pin);
    } else if (e.target.closest('[data-sheet]')) setSheet(!sheetOpen());
  });
  for (const [type, on] of [['mouseover', true], ['focusin', true], ['mouseout', false], ['focusout', false]])
    document.addEventListener(type, e => {
      const card = e.target.closest?.('.card');
      if (!card || card.contains(e.relatedTarget) || card.dataset.pin || (on && reducedMotion)) return;
      play(card, on);
    });

  // load and error do not bubble, so they are caught on the way down
  document.addEventListener('load', e => {
    if (e.target.tagName === 'IMG' && e.target.parentNode.classList.contains('thumb')) e.target.parentNode.classList.add('ok');
  }, true);
  document.addEventListener('error', e => {
    const el = e.target, card = el.closest?.('.card');
    if (!card || (el.tagName !== 'IMG' && el.tagName !== 'VIDEO')) return;
    if (el.tagName === 'VIDEO') stop(card);
    else if (el.dataset.anim && el.src === el.dataset.anim) { el.src = el.dataset.still; card.dataset.pin = ''; card.classList.remove('loading', 'playing'); } // a failed animation falls back to the still
    else if (el.parentNode.classList.contains('strip')) el.remove();
    else el.parentNode.classList.add('bad'); // only a failed still is "unavailable"
  }, true);

  function tidy() {
    // images that loaded or failed before this script ran
    document.querySelectorAll('.thumb:not(.ok):not(.bad) img').forEach(img => {
      if (img.complete) img.parentNode.classList.add(img.naturalWidth ? 'ok' : 'bad');
    });
    // a folded section clips its later rows: take those cards out of the tab order too,
    // and drop "All N" when everything already fits
    document.querySelectorAll('.grid.row').forEach(grid => {
      const cards = [...grid.children], top = cards[0]?.offsetTop;
      let shown = 0;
      for (const c of cards) { c.inert = c.offsetTop > top; if (!c.inert) shown++; }
      const toggle = grid.parentNode.querySelector('.toggle');
      if (toggle) toggle.hidden = shown >= +grid.dataset.total;
    });
  }
  addEventListener('DOMContentLoaded', tidy);
  addEventListener('resize', tidy);
  // Back and Forward reload the page, and the browser would reuse the scroll of the page being left
  addEventListener('popstate', e => { if (e.state?.htmx) scrollTo(0, 0); }); // in-page links such as "Skip to results" have no htmx state
  // htmx replaces the sidebar with the results; keep the sidebar where the user had scrolled it
  let sideScroll = 0;
  document.addEventListener('htmx:beforeSwap', () => { sideScroll = document.querySelector('aside')?.scrollTop ?? 0; });
  document.addEventListener('htmx:afterSettle', () => { const aside = document.querySelector('aside'); if (aside) aside.scrollTop = sideScroll; markSheet(); tidy(); });
  // these links vanish with the results they change, so keyboard focus moves to the new results, or to the sheet that covers them
  document.addEventListener('htmx:afterSettle', e => {
    if (document.activeElement === document.body && e.detail.requestConfig.elt.matches('#clear, #clear2, #allgames, #showsteam'))
      document.querySelector(sheetOpen() ? 'aside' : '#results').focus({ preventScroll: true });
    // an order arrow is replaced by its opposite: keep the keyboard on it
    if (e.detail.requestConfig.elt.matches('.dirbtn')) document.getElementById(e.detail.requestConfig.elt.id)?.focus({ preventScroll: true });
  });
  // a failed request leaves the old results up; the message goes where the user acted, and to screen readers
  for (const type of ['htmx:sendError', 'htmx:responseError'])
    document.addEventListener(type, e => {
      const { elt } = e.detail, message = 'Steam Points Shop Browser did not answer. Check that it is running, then reload the page.';
      document.getElementById('live').textContent = message;
      if (elt.matches('.toggle')) elt.textContent = 'Try again \u203a';
      else if (elt.matches('.more')) elt.querySelector('a').textContent = 'Try again';
      else { // a filter change: the counts no longer match the filters, until one that works replaces them
        for (const el of document.querySelectorAll('main .bar p, #done')) { el.textContent = message; el.classList.add('failed'); }
        scrollTo(0, 0); // where a filter change that works also goes
      }
    });
  // the search box sits outside the part htmx swaps, so follow links that change the search, such as "Clear filters"
  document.addEventListener('htmx:pushedIntoHistory', () => {
    const q = document.getElementById('q');
    if (document.activeElement !== q) q.value = new URLSearchParams(location.search).get('q') || '';
  });
})();
