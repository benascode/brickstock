// Counts parts without reloading the page. Without this script the forms work
// as usual.
"use strict";

// One request at a time: the last answer has the current progress.
let queue = Promise.resolve();
let waiting = 0;

document.addEventListener("submit", (event) => {
  const form = event.target;
  if (!form.matches(".count")) {
    const failed = document.querySelector(".part .warn:not([hidden])");
    if (failed && form.matches(".rest")) {
      // The unsaved count would be stored as complete.
      event.preventDefault();
      failed.scrollIntoView({ block: "center" });
      return;
    }
    if (!waiting) return;
    // Do not mark parts as complete while their counts are on the way.
    event.preventDefault();
    queue = queue.then(() => {
      if (!document.querySelector(".part .warn:not([hidden])")) form.submit();
    });
    return;
  }
  event.preventDefault();
  if (form.dataset.saving) return;
  const body = new URLSearchParams(new FormData(form, event.submitter));
  form.dataset.saving = "yes";
  form.elements.found.readOnly = true;
  waiting++;
  queue = queue.then(() => save(form, body)).finally(() => { waiting--; });
});

window.addEventListener("beforeunload", (event) => {
  if (waiting) event.preventDefault();
});

async function save(form, body) {
  const part = form.closest(".part");
  const warning = part.querySelector(".warn");
  try {
    const res = await fetch(form.action, {
      method: "POST", body, headers: { Accept: "application/json" }, signal: AbortSignal.timeout(15000),
    });
    if (res.redirected) { // logged out
      waiting = 0;
      location.reload();
      return;
    }
    if (!res.ok) throw new Error(res.status);
    const answer = await res.json();
    form.elements.found.value = answer.found;
    part.dataset.state = answer.state;
    for (const [key, value] of Object.entries(answer.progress)) {
      document.querySelector(`[data-progress="${key}"]`).textContent = value;
    }
    warning.hidden = true;
  } catch {
    warning.hidden = false;
  } finally {
    delete form.dataset.saving;
    form.elements.found.readOnly = false;
  }
}
