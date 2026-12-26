// This keeps the page new without leaving it. If the browser loaded it again as a whole, one failure, such as during an update of the
// controller, would leave the browser's own error page, which never tries again. An open page meets the pages of later versions, so
// these keep the attribute data-seen of the body and the element "lost". A page without data-seen stays as it is, except for the times.
"use strict";
(() => {
  const every = 10_000, soon = 5_000, patience = 15_000; // milliseconds
  const pause = () => 1000 * document.body.dataset.every || every; // some pages are new less often
  let timer, turn = 0, lost = false, shown = Date.now();

  // Times are written as how far away they are, and get older while the page is open, also without a connection. The clock of this
  // computer only says how much time has passed.
  function tell() {
    const now = Date.parse(document.body.dataset.now) + Date.now() - shown;
    const write = (e, text) => e.textContent === text || (e.textContent = text);
    for (const e of document.querySelectorAll("time")) {
      write(e, span(Math.floor(Math.abs(now - Date.parse(e.dateTime)) / 1000)));
    }
    const today = new Date(now).toISOString().slice(0, 10);
    for (const e of document.querySelectorAll("[data-at]")) { // like the function "when" in page.go
      const { at, full } = e.dataset, seconds = Math.floor((now - Date.parse(at)) / 1000);
      write(e, seconds < 3600 ? `${span(Math.max(0, seconds))} ago` : at.startsWith(today) ? full.slice(-5) : full);
    }
  }

  function span(seconds) { // like the function of the same name in page.go
    const minutes = Math.floor(seconds / 60), hours = Math.floor(minutes / 60);
    if (!minutes) {
      return `${seconds}s`;
    }
    return hours ? `${hours}h${minutes % 60 ? ` ${minutes % 60}m` : ""}` : `${minutes}m`;
  }

  // All animations count from the start of the page and not of their element, so new content goes on where the old one was.
  function align() {
    for (const a of document.getAnimations()) {
      a.startTime = 0;
    }
  }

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
      if (note.hidden) {
        const seen = document.createElement("time");
        seen.dateTime = document.body.dataset.now;
        seen.title = document.body.dataset.seen;
        note.querySelector("span").replaceChildren(seen, " ago");
        note.hidden = false;
        tell();
      }
    }
    timer = setTimeout(refresh, lost ? soon : pause());
  }

  // An open list to choose from would close when the page changes.
  function refresh() {
    if (document.activeElement?.tagName === "SELECT") {
      timer = setTimeout(refresh, soon);
    } else {
      load();
    }
  }

  function show(next) {
    const focused = document.activeElement?.getAttribute("href"), area = document.activeElement?.id;
    const areas = [...document.querySelectorAll(".scroll")].map((e) => [e.id, e.scrollLeft, e.scrollTop]);
    const [x, y] = [scrollX, scrollY];
    document.title = next.title;
    Object.assign(document.body.dataset, next.body.dataset);
    shown = Date.now();
    document.body.replaceChildren(...next.body.childNodes);
    align();
    for (const [id, left, top] of areas) {
      document.getElementById(id)?.scrollTo(left, top);
    }
    scrollTo(x, y);
    if (area && document.getElementById(area)) {
      document.getElementById(area).focus({ preventScroll: true });
    } else if (focused) {
      [...document.links].find((a) => a.getAttribute("href") === focused)?.focus({ preventScroll: true });
    }
  }

  // The time of the charts, the order of a table and what is chosen in a list change in place too. Without a connection the choice waits for it.
  document.addEventListener("click", (event) => {
    const link = event.target.closest?.("nav a, th a");
    if (link && document.body.dataset.seen && event.button === 0 && !event.metaKey && !event.ctrlKey && !event.shiftKey && !event.altKey) {
      event.preventDefault();
      history.replaceState(null, "", link.href);
      load();
    }
  });
  document.addEventListener("change", (event) => {
    const form = event.target.closest?.("form.live");
    if (form) {
      history.replaceState(null, "", `${form.getAttribute("action")}?${new URLSearchParams([...new FormData(form)].filter(([, value]) => value))}`);
      load();
    }
  });
  // Browsers slow down the clock of a page that nobody sees.
  document.addEventListener("visibilitychange", () => {
    if (!document.hidden) {
      tell();
      if (document.body.dataset.seen) {
        load();
      }
    }
  });
  addEventListener("load", align);
  addEventListener("DOMContentLoaded", () => {
    if (document.body.dataset.seen) {
      timer = setTimeout(refresh, pause());
    }
    setInterval(() => document.hidden || tell(), 1000);
  });
})();
