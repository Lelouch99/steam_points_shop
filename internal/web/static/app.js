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
    document.querySelector('aside').role = sheetOpen() ? 'dialog' : null;
    for (const el of document.querySelectorAll('main, footer, .skip')) el.inert = sheetOpen();
  }
  function setSheet(open, focus) {
    document.body.classList.toggle('sheet', open);
    markSheet();
    document.querySelector(focus).focus();
  }
  // The open sheet is a history entry of its own on top of the page's, with the same address, so that Back closes it.
  // Every other way to close it goes Back too, which leaves no entry behind.
  let sheetURL, closing; // closing: a close is on its way, and focus goes to this selector
  function pushSheet() {
    sheetURL = location.href;
    history.scrollRestoration = 'manual'; // closing the sheet must not move the results; both entries need it
    history.pushState({ sheet: true }, '');
  }
  function openSheet() {
    history.replaceState({ htmx: true }, ''); // what htmx does to an entry it leaves: Back to it reloads
    pushSheet();
    setSheet(true, 'aside');
  }
  function closeSheet(focus = '#fbtn') {
    if (closing) return;
    closing = focus;
    history.back();
  }
  // registered before htmx's own handler, which would reload the page
  addEventListener('popstate', e => {
    if (e.state?.sheet) return history.back(); // Forward to a sheet that was closed: skip it
    if (!sheetOpen()) return;
    const asked = closing;
    closing = null;
    setSheet(false, asked || '#fbtn');
    if (location.href !== sheetURL) {
      if (!asked) return; // Back past several entries at once: another view
      history.pushState({ htmx: true }, '', sheetURL); // new results came in while the sheet was closing
    }
    history.scrollRestoration = 'auto';
    e.stopImmediatePropagation();
  });
  // a filter changed in the sheet: its results take over the sheet's entry, and the sheet gets a new one on top
  document.addEventListener('htmx:beforeHistoryUpdate', e => { if (sheetOpen()) e.detail.history.type = 'replace'; });
  document.addEventListener('htmx:replacedInHistory', pushSheet);

  document.addEventListener('keydown', e => { if (e.key === 'Escape' && sheetOpen()) closeSheet(); });
  // Enter in the search box shows the results: the sheet closes, and so does a touch screen's keyboard
  document.addEventListener('submit', () => {
    const q = document.getElementById('q'), touch = matchMedia('(pointer: coarse)').matches;
    if (document.activeElement !== q) return;
    if (touch) q.blur();
    if (sheetOpen()) closeSheet(touch ? '#fbtn' : '#q');
  });
  // a wide window has no sheet, and no button to close it with
  matchMedia('(max-width: 800px), (max-height: 500px)').addEventListener('change', () => { if (sheetOpen()) closeSheet(); });
  // a page loads with the sheet shut: when reloaded or come back to with it open, leave the sheet's entry
  if (history.state?.sheet) history.back();
  else history.scrollRestoration = 'auto';

  document.addEventListener('click', e => {
    const button = e.target.closest('[data-play]');
    if (button) { // the play button pins the animation on, for touch and for reduced motion
      const card = button.closest('.card');
      card.dataset.pin = card.dataset.pin ? '' : '1';
      play(card, !!card.dataset.pin);
    } else if (e.target.closest('[data-sheet]')) sheetOpen() ? closeSheet() : openSheet();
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

  // the title wraps on narrow screens and at larger text, and what sits under the header has to follow it
  const header = document.querySelector('.top');
  new ResizeObserver(() => document.documentElement.style.setProperty('--top', header.offsetHeight + 'px')).observe(header);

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
    if (document.activeElement === document.body && e.detail.requestConfig.elt.matches('#reset, #allgames, #showsteam'))
      document.querySelector(sheetOpen() ? 'aside' : '#results').focus({ preventScroll: true });
    // an order arrow is replaced by its opposite: keep the keyboard on it
    if (e.detail.requestConfig.elt.matches('.dirbtn')) document.getElementById(e.detail.requestConfig.elt.id)?.focus({ preventScroll: true });
    // "Fewer" goes back to the section's heading, unless its place on the page is still in view
    if (e.detail.requestConfig.elt.matches('.toggle[aria-expanded=true]')) {
      const section = document.getElementById(e.detail.requestConfig.target.id);
      if (section?.getBoundingClientRect().top < header.offsetHeight) section.scrollIntoView();
    }
  });
  // a failed request leaves the old results up; the message goes where the user acted, and to screen readers
  for (const type of ['htmx:sendError', 'htmx:responseError'])
    document.addEventListener(type, e => {
      const { elt } = e.detail, message = 'Steam Points Shop Browser did not answer. Check that it is running, then reload the page.';
      document.getElementById('live').textContent = message;
      if (elt.matches('.toggle')) elt.firstChild.data = 'Try again \u203a';
      else if (elt.matches('.more')) elt.querySelector('a').textContent = 'Try again';
      else { // a filter change: the counts no longer match the filters, until one that works replaces them
        for (const el of document.querySelectorAll('main .bar p, #done')) { el.textContent = message; el.classList.add('failed'); }
        scrollTo(0, 0); // where a filter change that works also goes
      }
    });
  // on one game's page ("app" in the address) the sort lists stay in that game; every other filter leaves it
  document.addEventListener('htmx:configRequest', e => {
    const app = new URLSearchParams(location.search).get('app');
    if (app && e.detail.triggeringEvent?.target.matches?.('.sorter select')) e.detail.parameters.app = app;
  });
  // the search box sits outside the part htmx swaps, so follow links that change the search, such as "Reset"
  for (const type of ['htmx:pushedIntoHistory', 'htmx:replacedInHistory'])
    document.addEventListener(type, () => {
      const q = document.getElementById('q');
      if (document.activeElement !== q) q.value = new URLSearchParams(location.search).get('q') || '';
    });
})();
