// This keeps the page new without leaving it. If the browser loaded it again as a whole, one failure, such as during an update of the
// controller, would leave the browser's own error page, which never tries again. An open page meets the pages of later versions, so
// these keep the attribute data-seen of the body and the element "lost".
"use strict";
(() => {
  const every = 10_000, soon = 5_000, patience = 15_000; // milliseconds
  let timer, turn = 0, lost = false;

  async function load() {
    clearTimeout(timer);
    const mine = ++turn;
    let next = null;
    try {
      const answer = await fetch(location.href, { cache: "no-store", signal: AbortSignal.timeout(patience) });
      // A proxy in front answers too when the controller does not: with an error, or with a page of its own.
      const page = answer.ok ? new DOMParser().parseFromString(await answer.text(), "text/html") : null;
      next = page?.body.dataset.seen ? page : null;
    } catch {
      // no connection
    }
    if (mine !== turn) {
      return; // somebody has chosen something else meanwhile
    }
    lost = !next;
    if (next) {
      show(next);
    } else {
      const note = document.getElementById("lost");
      note.querySelector("span").textContent = document.body.dataset.seen;
      note.hidden = false;
    }
    timer = setTimeout(load, lost ? soon : every);
  }

  function show(next) {
    const focused = document.activeElement?.getAttribute("href"), area = document.activeElement?.id;
    const areas = [...document.querySelectorAll(".scroll")].map((e) => [e.id, e.scrollLeft, e.scrollTop]);
    const [x, y] = [scrollX, scrollY];
    document.title = next.title;
    document.body.dataset.seen = next.body.dataset.seen;
    document.body.replaceChildren(...next.body.childNodes);
    for (const [id, left, top] of areas) {
      document.getElementById(id)?.scrollTo(left, top);
    }
    scrollTo(x, y);
    if (focused) {
      [...document.links].find((a) => a.getAttribute("href") === focused)?.focus({ preventScroll: true });
    } else if (area) {
      document.getElementById(area)?.focus({ preventScroll: true });
    }
  }

  // The time of the charts changes in place too. Without a connection the choice waits for it.
  document.addEventListener("click", (event) => {
    const link = event.target.closest?.("nav a");
    if (link && event.button === 0 && !event.metaKey && !event.ctrlKey && !event.shiftKey && !event.altKey) {
      event.preventDefault();
      history.replaceState(null, "", link.href);
      load();
    }
  });
  // Browsers slow down the clock of a page that nobody sees.
  document.addEventListener("visibilitychange", () => {
    if (!document.hidden) {
      load();
    }
  });
  timer = setTimeout(load, every);
})();
