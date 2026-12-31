// This keeps the page new without leaving it. If the browser loaded it again as a whole, one failure, such as during an update of the
// controller, would leave the browser's own error page, which never tries again. An open page meets the pages of later versions, so
// these keep the attributes data-seen and data-every of the body and the element "lost". A page without data-seen stays as it is, except for the times.
"use strict";
(() => {
  const soon = 5_000, patience = 15_000; // milliseconds
  // How often a page is new is a choice of whoever looks at it, for each kind of page. 0 is never.
  const place = `runner-fleet refresh ${location.pathname.split("/").pop() || "now"}`;
  let chosen = null;
  try {
    chosen = localStorage.getItem(place);
  } catch {
    // the browser keeps nothing, so the choice is only for this page
  }
  const known = () => [...document.querySelectorAll("#pace option")].some((o) => o.value === chosen);
  const pause = () => 1000 * (known() ? chosen : document.body.dataset.every ?? 10);

  function choose() { // shows the choice, also in new content
    const pace = document.getElementById("pace");
    if (pace) {
      pace.value = pause() / 1000;
      document.getElementById("refresh").hidden = false;
    }
    document.body.classList.toggle("off", !pause());
    const zoom = document.getElementById("zoom");
    if (zoom) {
      zoom.hidden = false;
      if (enlarged && !document.getElementById("large")) {
        enlarge(zoom);
      }
    }
  }

  // The most important blocks in large, above the page. They are the same ones, so everything in them works and stays new. The entry of the
  // history remembers it, so it is still so after a new page or a way back.
  let enlarged = !!history.state?.zoom;
  function enlarge(button) {
    const view = document.createElement("dialog"), taken = [];
    const take = (e, rest) => {
      e.replaceWith(rest);
      taken.push([rest, e]);
      view.append(e);
    };
    view.id = "large";
    view.setAttribute("aria-label", document.querySelector("h1").textContent);
    take(document.getElementById("lost"), document.createComment("")); // what it says must not be behind the view
    for (const e of document.querySelectorAll("[data-large]")) { // an empty one of the same size stays, so the page behind does not move
      const rest = e.cloneNode(false);
      rest.removeAttribute("id");
      rest.style.height = `${e.getBoundingClientRect().height}px`;
      take(e, rest);
    }
    take(button, document.createComment(""));
    view.querySelector("header").append(button);
    name(button, "Close");
    button.autofocus = true;
    document.body.append(view);
    view.addEventListener("close", () => {
      keep(false);
      for (const [rest, e] of taken.reverse()) {
        rest.replaceWith(e);
      }
      view.remove();
      name(button, "Larger");
      button.autofocus = false;
      button.focus({ preventScroll: true });
      pin();
    });
    view.showModal();
    pin();
  }
  const name = (button, title) => {
    button.title = title;
    button.setAttribute("aria-label", title);
  };
  const keep = (zoom) => {
    enlarged = zoom;
    history.replaceState(zoom ? { zoom } : null, "");
  };
  const beside = (view, { clientX: x, clientY: y }) => {
    const { left, right, top, bottom } = view.getBoundingClientRect();
    return x < left || x > right || y < top || y > bottom;
  };
  let timer, typing, turn = 0, lost = false, held = false, ahead;

  // How far the controller's clock is ahead of the one here. Each answer was on its way for a while, so it says too little, and the
  // largest is the best: with it no time ever goes back. If they are far apart, somebody has set a clock.
  function compare() {
    const one = Date.parse(document.body.dataset.now) - Date.now();
    ahead = Math.abs(one - ahead) < patience ? Math.max(one, ahead) : one;
  }

  // Times are written as how far away they are, and get older each second while the page is open, also without a connection.
  function tell() {
    const now = Date.now() + ahead, second = (t) => Math.floor(t / 1000); // all change at the same moment
    const write = (e, text) => e.textContent === text || (e.textContent = text);
    for (const e of document.querySelectorAll("time")) {
      const seconds = Math.abs(second(now) - second(Date.parse(e.dateTime)));
      write(e, "exact" in e.dataset ? counted(seconds) : "short" in e.dataset ? short(seconds) : elapsed(seconds));
    }
    const today = new Date(now).toISOString().slice(0, 10);
    for (const e of document.querySelectorAll("[data-at]")) { // like the function "when" in page.go
      const { at, full } = e.dataset, seconds = second(now) - second(Date.parse(at));
      write(e, seconds < 3600 ? `${elapsed(Math.max(0, seconds))} ago` : at.startsWith(today) ? full.slice(-5) : full);
    }
  }

  // These are like the functions of the same names in page.go, and short like age.
  function elapsed(seconds) {
    const minutes = Math.floor(seconds / 60), hours = Math.floor(minutes / 60);
    return hours ? `${hours}h${minutes % 60 ? ` ${minutes % 60}m` : ""}` : counted(seconds);
  }

  function short(seconds) {
    return seconds < 60 ? "now" : seconds < 3600 ? `${Math.floor(seconds / 60)}m` : `${Math.floor(seconds / 3600)}h`;
  }

  function counted(seconds) {
    const minutes = Math.floor(seconds / 60), hours = Math.floor(minutes / 60), two = (n) => String(n % 60).padStart(2, "0");
    return hours ? `${hours}h${two(minutes)}m${two(seconds)}s` : minutes ? `${minutes}m${two(seconds)}s` : `${seconds}s`;
  }

  function tick() {
    if (!document.hidden) {
      tell();
    }
    setTimeout(tick, 1010 - (((Date.now() + ahead) % 1000) + 1000) % 1000); // just after the next second begins
  }

  // All animations count from the start of the page and not of their element, so new content goes on where the old one was.
  function align() {
    for (const a of document.getAnimations()) {
      a.startTime = 0;
    }
  }

  // The most important numbers stay in sight, but not twice.
  function pin() {
    const figures = document.getElementById("figures");
    document.body.classList.toggle("scrolled", !!figures && figures.getBoundingClientRect().bottom < 0);
  }
  addEventListener("scroll", pin, { passive: true });
  addEventListener("resize", pin);

  // The row below the pointer is marked, so it is easy to follow. A browser may notice only with the next movement that there is a new row.
  let pointer = null;
  function under() {
    document.querySelector(".under")?.classList.remove("under");
  }
  function follow(event) {
    pointer = event ? [event.clientX, event.clientY] : null;
    under();
    label();
  }
  addEventListener("pointermove", follow, { passive: true });
  addEventListener("pointerdown", follow, { passive: true });
  addEventListener("pointercancel", () => follow(null)); // a finger scrolls
  addEventListener("scroll", () => {
    under();
    label();
  }, { passive: true, capture: true });
  document.documentElement.addEventListener("pointerleave", (event) => {
    if (event.pointerType !== "touch") { // a finger always leaves, and what it has pointed at should stay
      follow(null);
    }
  });

  // The numbers of a chart stand beside the pointer at once. Without this script the browser shows them after a while, from the same titles.
  const numbers = document.createElement("div");
  numbers.className = "numbers";
  numbers.setAttribute("aria-hidden", "true");
  function label() {
    way();
    document.querySelector(".spot.at")?.classList.remove("at");
    const area = pointer && document.elementFromPoint(...pointer)?.closest(".chart, .spark");
    const text = area && (area.matches(".spark") ? small(area) : large(area));
    if (!text) {
      numbers.remove();
      return;
    }
    const keys = new Map([...area.parentElement.querySelectorAll("figcaption .key")].map((e) => [e.textContent, e.className]));
    const [when, ...lines] = text.split("\n");
    numbers.replaceChildren(row(when), ...lines.map((line) => {
      const [name, value] = line.split(": ");
      if (!value) {
        return row(line);
      }
      const key = document.createElement("i"), strong = document.createElement("b");
      key.className = keys.get(name) ?? "";
      strong.textContent = value;
      return row(...(keys.size ? [key] : []), strong, ` ${name}`);
    }));
    document.body.append(numbers);
    const [x, y] = pointer, away = 14, { offsetWidth: wide, offsetHeight: high } = numbers;
    numbers.style.left = `${x + away + wide < document.documentElement.clientWidth ? x + away : Math.max(0, x - away - wide)}px`;
    numbers.style.top = `${y + away + high < innerHeight ? y + away : Math.max(0, y - away - high)}px`;
  }

  // The places of a flow in order stand at its name in the list, and the one where the job went is marked. Without this script the title says the order in words.
  const ways = document.createElement("div");
  let wayOf = null; // the cell
  ways.className = "ways";
  ways.setAttribute("aria-hidden", "true");
  function way() {
    const cell = (pointer && document.elementFromPoint(...pointer)?.closest(".flow-of[data-kinds]")) || null;
    if (cell !== wayOf || (cell && !ways.isConnected)) {
      wayOf = cell;
      ways.remove();
      if (!cell) {
        return;
      }
      const { place, note } = cell.dataset, kinds = cell.dataset.kinds.split(", ");
      const flows = [...document.getElementById("ways").content.children].flatMap((e) => {
        const own = e.dataset.kinds.split(", ").filter((kind) => kinds.includes(kind));
        if (!own.length) {
          return [];
        }
        const flow = document.importNode(e, true), at = [...flow.querySelectorAll("[data-place]")].find((e) => e.dataset.place === place);
        flow.querySelector("h3").textContent = own.join(" or ");
        if (at) {
          at.className = "at";
          at.closest("ol > li").className = "now";
          at.closest("ul").before(row("● The job went here"));
        } else {
          flow.append(row(`The job went to ${place.replace("profile ", "")}, which is not in this flow any more.`));
        }
        return [flow];
      });
      if (!flows.length) {
        return; // it is not in the configuration any more, and the title says so much
      }
      cell.removeAttribute("title"); // or the browser would show that too
      ways.replaceChildren(...flows, ...(note ? [row(`${note}.`)] : []));
      (document.getElementById("large") ?? document.body).append(ways); // nothing else is above the large view
    }
    if (ways.isConnected) {
      const { left, top, bottom } = cell.getBoundingClientRect(), { offsetWidth: wide, offsetHeight: high } = ways, gap = 4, edge = 8;
      ways.style.left = `${Math.max(edge, Math.min(left - edge, document.documentElement.clientWidth - wide - edge))}px`;
      ways.style.top = `${bottom + gap + high < innerHeight ? bottom + gap : Math.max(edge, top - gap - high)}px`;
    }
  }

  function row(...parts) {
    const line = document.createElement("p");
    line.append(...parts);
    return line;
  }

  // The text for the step of a chart that is above or below the pointer. It stands in for the title, or the browser would show that too.
  function large(chart) {
    const spot = [...chart.querySelectorAll(".spot")].find((e) => {
      const { left, right } = e.getBoundingClientRect();
      return left <= pointer[0] && pointer[0] <= right;
    });
    const title = spot?.querySelector("title");
    if (title) {
      spot.dataset.text = title.textContent;
      title.remove();
    }
    spot?.classList.add("at");
    return spot?.dataset.text;
  }

  // The same for the small line in a row of a table. All of them have the same steps, so these are only once in the page. A line ends today, also if the
  // steps go on until the end of the month.
  function small(cell) {
    const { steps, name } = cell.closest("table").dataset, line = cell.querySelector("svg"), { left, width } = line.getBoundingClientRect();
    const values = line.dataset.values.split("|"), n = Math.floor((pointer[0] - left) / width * values.length);
    return values[n] && `${steps.split("|")[n]}\n${name}: ${values[n]}`;
  }

  const silent = "▲ No connection · ";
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
    // A new controller does not know yet what the one before it knew. Until it does, what is here is better.
    held = !!next && "starting" in next.body.dataset && !("starting" in document.body.dataset);
    if (held) {
      document.getElementById("lost").hidden = true;
      document.title = document.title.replace(silent, "");
      document.getElementById("change")?.removeAttribute("hidden");
    } else if (next && next.body.dataset.look !== document.body.dataset.look) {
      location.reload(); // another version, with a style and a script of its own
      return;
    } else if (next) {
      show(next);
    } else {
      const note = document.getElementById("lost");
      if (note.hidden) {
        const seen = document.createElement("time");
        seen.dateTime = document.body.dataset.now;
        seen.title = document.body.dataset.seen;
        note.querySelector("span").replaceChildren(seen, " ago");
        note.hidden = false;
        document.title = silent + document.title; // the numbers in it are old
        tell();
      }
    }
    wait();
  }

  function wait() {
    clearTimeout(timer);
    if (lost || held || pause()) {
      timer = setTimeout(refresh, lost || held ? soon : pause());
    }
  }

  // An open list to choose from would close when the page changes.
  function refresh() {
    if (document.activeElement?.tagName === "SELECT") {
      timer = setTimeout(refresh, soon);
    } else {
      load();
    }
  }

  // What is chosen in a form goes into the address. The page has it already if somebody leaves a field after typing.
  function apply(form) {
    if (!form) {
      return;
    }
    clearTimeout(typing);
    const chosen = new URLSearchParams([...new FormData(form)].filter(([, value]) => value.trim())).toString();
    const address = new URL(form.getAttribute("action") + (chosen && `?${chosen}`), location.href).href;
    if (address !== location.href) {
      history.replaceState(null, "", address);
      load();
    }
  }

  function show(next) {
    const focused = document.activeElement?.getAttribute("href"), area = document.activeElement?.id;
    const areas = [...document.querySelectorAll(".scroll, #large")].map((e) => [e.id, e.scrollLeft, e.scrollTop]);
    const open = [...document.querySelectorAll("details[open]")].map((e) => e.id);
    const [x, y] = [scrollX, scrollY];
    const field = document.activeElement?.type === "search" ? document.activeElement : null; // somebody may be typing in it
    document.title = next.title;
    delete document.body.dataset.starting;
    Object.assign(document.body.dataset, next.body.dataset);
    compare();
    document.body.replaceChildren(...next.body.childNodes);
    choose();
    tell();
    align();
    for (const id of open) {
      document.getElementById(id)?.setAttribute("open", "");
    }
    for (const [id, left, top] of areas) {
      document.getElementById(id)?.scrollTo(left, top);
    }
    scrollTo(x, y);
    pin();
    if (pointer) {
      document.elementFromPoint(...pointer)?.closest("tbody tr")?.classList.add("under");
    }
    label();
    if (area && document.getElementById(area)) {
      const same = document.getElementById(area);
      if (field) {
        same.value = field.value;
      }
      same.focus({ preventScroll: true });
      if (field) {
        same.setSelectionRange(field.selectionStart, field.selectionEnd);
      }
    } else if (focused) {
      [...document.links].find((a) => a.getAttribute("href") === focused)?.focus({ preventScroll: true });
    }
  }

  // The time of the charts, the order of a table and what is chosen in a list change in place too. Without a connection the choice waits for it.
  document.addEventListener("click", (event) => {
    if (event.target.id === "again") {
      load();
    }
    const zoom = event.target.closest?.("#zoom"), view = document.getElementById("large");
    if (view && (zoom || (event.target === view && beside(view, event)))) {
      view.close();
    } else if (zoom) {
      keep(true);
      enlarge(zoom);
    }
    const link = event.target.closest?.("nav a, th a");
    if (link && document.body.dataset.seen && event.button === 0 && !event.metaKey && !event.ctrlKey && !event.shiftKey && !event.altKey) {
      event.preventDefault();
      history.replaceState(history.state, "", link.href);
      load();
    }
  });
  document.addEventListener("change", (event) => {
    if (event.target.id === "pace") {
      chosen = event.target.value;
      try {
        localStorage.setItem(place, chosen);
      } catch {
        // see above
      }
      event.target.blur(); // it is not open any more
      choose();
      wait();
      if (pause()) {
        load();
      }
    }
    apply(event.target.closest?.("form.live"));
  });
  document.addEventListener("input", (event) => {
    if (event.target.type === "search") {
      clearTimeout(typing);
      typing = setTimeout(() => apply(document.getElementById(event.target.id)?.form), 300);
    }
  });
  document.addEventListener("submit", (event) => {
    if (event.target.matches("form.live")) {
      event.preventDefault();
      apply(event.target);
    }
  });
  // Browsers slow down the clock of a page that nobody sees.
  document.addEventListener("visibilitychange", () => {
    if (!document.hidden) {
      tell();
      if (document.body.dataset.seen && pause()) {
        load();
      }
    }
  });
  addEventListener("load", align);
  addEventListener("DOMContentLoaded", () => {
    if (document.body.dataset.seen) {
      choose();
      wait();
    }
    if (document.body.dataset.now) {
      compare();
      tick();
      pin();
    }
  });
})();
