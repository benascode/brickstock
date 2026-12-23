// Counts parts without reloading the page. Without this script the forms work
// as usual.
"use strict";

// One request at a time: the last answer has the current state.
let queue = Promise.resolve();
let waiting = 0;
let bulk = false; // a bulk button waits for the counts before it
let leaving = false; // the page is about to be replaced

// Texts of the page in its language.
const text = (name) => document.querySelector("[data-live]").dataset[name];

const edited = (form) => form.elements.found.value !== form.elements.found.defaultValue;
const failed = (form) => !form.closest(".part").querySelector(".warn").hidden;
const unsaved = () => [...document.querySelectorAll(".count")].find((form) => edited(form) || failed(form));

document.addEventListener("submit", (event) => {
  const form = event.target;
  if (form.matches(".rest")) {
    // Do not mark parts as complete while their counts are on the way, or
    // when somebody has typed another number.
    event.preventDefault();
    if (bulk) return;
    bulk = true;
    queue = queue.then(() => {
      bulk = false;
      const open = form.matches(".reset") ? undefined : unsaved();
      if (!open) {
        leaving = true;
        return form.submit();
      }
      open.closest(".part").querySelector(".warn").hidden = false;
      open.elements.found.focus();
    });
    return;
  }
  if (!form.matches(".count")) return;
  event.preventDefault();
  if (form.dataset.saving || bulk || leaving) return;
  const body = new URLSearchParams(new FormData(form, event.submitter));
  form.dataset.saving = "yes";
  form.elements.found.readOnly = true;
  waiting++;
  queue = queue.then(() => save(form, body)).finally(() => { waiting--; });
});

window.addEventListener("beforeunload", (event) => {
  if (!leaving && (waiting || unsaved())) event.preventDefault();
});

async function save(form, body) {
  const warning = form.closest(".part").querySelector(".warn");
  const conflict = form.closest(".part").querySelector(".conflict");
  try {
    const count = await ask(form.action, { method: "POST", body, headers: { Accept: "application/json" }, signal: AbortSignal.timeout(15000) });
    show(count, form);
    warning.hidden = true;
    conflict.hidden = !count.conflict;
    if (count.conflict) {
      // Keep the own number. It counts if the person saves it once more.
      const input = form.elements.found;
      const others = input.value || text("open");
      input.value = body.get("all") ?? body.get("found");
      conflict.textContent = `${text("conflict")} ${others}. ${text("overwrite")}`;
      return;
    }
    document.querySelector("#saved").textContent = `${text("saved")}: ${form.elements.found.getAttribute("aria-label")}`;
  } catch {
    warning.hidden = false;
  } finally {
    delete form.dataset.saving;
    form.elements.found.readOnly = false;
  }
}

async function ask(url, options) {
  const res = await fetch(url, options);
  document.querySelector("#expired").hidden = !res.redirected; // to the login
  if (res.redirected || !(res.ok || res.status === 409)) throw new Error(res.status);
  return res.json();
}

// show brings the page to the state of the server. Several people can count at
// the same time, so any part may have changed.
function show(count, saved) {
  for (const form of document.querySelectorAll(".count")) {
    const input = form.elements.found;
    const found = count.found[form.dataset.part];
    form.closest(".part").dataset.state = found === undefined ? "open" : found < Number(input.max) ? "missing" : "complete";
    // Leave alone what somebody is typing or saving.
    if (form !== saved && (form.dataset.saving || input === document.activeElement || edited(form) || failed(form))) continue;
    input.defaultValue = found ?? "";
    input.value = input.defaultValue;
    form.elements.seen.value = input.defaultValue;
  }
  for (const [key, value] of Object.entries(count.progress)) {
    document.querySelector(`[data-progress="${key}"]`).textContent = value;
  }
  document.querySelector("progress").value = count.progress.counted;
  for (const color of document.querySelectorAll("[data-color]")) {
    color.textContent = count.open[color.dataset.color] || text("done");
  }
}

// The page comes back from the cache of the browser.
window.addEventListener("pageshow", () => { leaving = false; });

// Ask what the others have counted, one request after the other with the own
// counts, so that no old answer replaces a new one.
const live = document.querySelector("[data-live]")?.dataset.live;
if (live) {
  setInterval(() => {
    if (document.hidden || waiting) return;
    // A failed request does not matter, the next one follows.
    queue = queue.then(() => ask(live, { signal: AbortSignal.timeout(3000) }).then((count) => show(count), () => {}));
  }, 4000);
}
document.querySelector(".colors [aria-current]")?.scrollIntoView({ inline: "center", block: "nearest" });

// The filter works at once with mouse and finger. With the keyboard every
// arrow key would load a page, so there it is the button.
let pointer = false;
document.addEventListener("pointerdown", () => { pointer = true; });
document.addEventListener("keydown", () => { pointer = false; });
document.addEventListener("change", (event) => {
  if (pointer && event.target.form?.matches(".finder") && event.target.type !== "search") event.target.form.requestSubmit();
});
