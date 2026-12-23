import { expect, test } from "@playwright/test";
import AxeBuilder from "@axe-core/playwright";
import htmlhint from "htmlhint";

const { HTMLHint } = htmlhint;

// Needs a fresh installation with demo.sql and its setup code.
const password = "only-for-this-test";
const session = "results/session.json";

const rules = {
  "alt-require": true, "attr-lowercase": ["viewBox"], "attr-no-duplication": true, "attr-value-double-quotes": true,
  "button-type-require": false, "doctype-first": true, "html-lang-require": true, "id-unique": true,
  "input-requires-label": false, "inline-script-disabled": true, "inline-style-disabled": true,
  "meta-charset-require": true, "meta-viewport-require": true, "spec-char-escape": true, "src-not-empty": true,
  "tag-pair": true, "tagname-lowercase": true, "title-require": true,
};

const pages = [
  "/", "/?location=1&parts=missing", "/sets/1", "/sets/1/parts", "/sets/1/parts?color=Red&show=open", "/missing", "/add?q=x",
  "/order", "/orders", "/orders/1", "/locations", "/admin", "/account", "/sets/999",
];

test.describe.configure({ mode: "serial" });

test("set up and order", async ({ page }) => {
  await page.goto("/");
  await expect(page).toHaveURL(/setup/);
  await check(page);
  await page.getByLabel("Einrichtungscode").fill(process.env.SETUP_CODE);
  await page.getByLabel("Name").fill("Anna");
  await page.getByLabel("Passwort").fill(password);
  await page.getByRole("button", { name: "Konto anlegen" }).click();
  await expect(page.getByRole("heading", { level: 1 })).toHaveText("Sets");
  await page.context().storageState({ path: session });

  await page.goto("/sets/2/parts");
  await page.getByLabel("Gefunden").fill("3");
  await page.getByRole("button", { name: "OK" }).click();
  await expect(page.locator(".part")).toHaveAttribute("data-state", "missing");
  await page.goto("/order");
  await page.getByRole("button", { name: /vorbereiten/ }).click();
  await expect(page).toHaveURL(/orders\/1/);
});

for (const colorScheme of ["light", "dark"]) {
  for (const [name, viewport] of Object.entries({ desktop: { width: 1280, height: 860 }, phone: { width: 360, height: 740 } })) {
    test.describe(`${name}, ${colorScheme}`, () => {
      test.use({ colorScheme, viewport, storageState: session });
      test("pages are accessible and valid", async ({ page, browser }) => {
        for (const path of pages) {
          const res = await page.goto(path);
          expect(res.status(), path).toBe(path === "/sets/999" ? 404 : 200);
          expect(new URL(page.url()).pathname, path).toBe(path.split("?")[0]);
          await check(page);
        }
        await page.goto("/");
        await page.getByRole("button", { name: "Mehr" }).click();
        await expect(page.getByRole("link", { name: "Standorte" })).toBeVisible();
        await check(page);

        const guest = await browser.newContext({ colorScheme, viewport, storageState: undefined });
        const login = await guest.newPage();
        await login.goto("/login");
        await check(login);
        await guest.close();
      });
    });
  }
}

test("everything in English", async ({ browser }) => {
  const page = await (await browser.newContext({ storageState: session, viewport: { width: 360, height: 740 } })).newPage();
  await page.goto("/account");
  await page.getByLabel("Sprache").selectOption("English");
  await page.getByRole("button", { name: "Sprache ändern" }).click();
  await expect(page.getByRole("heading", { level: 1 })).toHaveText("My account");
  for (const path of pages) {
    await page.goto(path);
    await check(page);
    expect(await page.locator("body").innerText(), path).not.toMatch(/[äöüß«»]|\b(und|der|die|das|nicht|Teile|Kein|Alle)\b/i);
  }
  // Texts of the script
  await page.goto("/sets/1/parts?color=Yellow");
  await page.getByRole("button", { name: "OK" }).click();
  await expect(page.getByRole("status")).toContainText("Saved");
  await page.goto("/account");
  await page.getByLabel("Language").selectOption("Deutsch");
  await page.getByRole("button", { name: "Change language" }).click();
  await expect(page.getByRole("heading", { level: 1 })).toHaveText("Mein Konto");
});

test("a backup brings everything back", async ({ browser }) => {
  const page = await (await browser.newContext({ storageState: session, viewport: { width: 360, height: 740 } })).newPage();
  await page.goto("/admin");
  const waiting = page.waitForEvent("download");
  await page.getByRole("link", { name: "Backup herunterladen" }).click();
  const file = await (await waiting).path();
  await page.getByText("Backup einspielen", { exact: true }).click();
  await check(page);
  await page.getByLabel("Dein Passwort").fill("falsches Passwort");
  await page.getByLabel("Backup-Datei").setInputFiles({ name: "x.tar", mimeType: "application/x-tar", buffer: Buffer.from("x") });
  await page.getByRole("button", { name: "Alles ersetzen" }).click();
  await expect(page.getByRole("alert")).toHaveText("Das bisherige Passwort stimmt nicht.");
  expect(file).toBeTruthy();
});

test("two people count different colors", async ({ browser }) => {
  const [anna, ben] = await Promise.all([1, 2].map(async () => (await browser.newContext({ storageState: session })).newPage()));
  await anna.goto("/sets/1/parts");
  await anna.getByRole("link", { name: /^Rot/ }).click();
  await ben.goto("/sets/1/parts?color=Blue");
  await expect(anna.locator(".part")).toHaveCount(3);
  await expect(ben.locator(".part")).toHaveCount(1);

  // Ben is typing while Anna counts: he sees her count and keeps his number.
  await ben.getByLabel("Gefunden").fill("7");
  await anna.getByRole("button", { name: "Alle 12" }).click();
  await expect(anna.locator('[data-color="Red"]')).toHaveText("8");
  await expect(ben.locator('[data-color="Red"]')).toHaveText("8");
  await expect(ben.locator('[data-progress="counted"]')).toHaveText("12");
  await expect(ben.getByLabel("Gefunden")).toHaveValue("7");
  await ben.getByLabel("Gefunden").press("Enter");
  await expect(ben.getByRole("status")).toContainText("Gespeichert");
  await expect(ben.getByLabel("Gefunden")).toHaveValue("7");
  await expect(anna.locator('[data-color="Blue"]')).toHaveText("fertig");
  await expect(anna.locator('[data-progress="missing"]')).toHaveText("1");

  // The same part on two pages.
  await ben.goto("/sets/1/parts?color=Red");
  await anna.getByRole("button", { name: "Alle 6" }).click();
  const brick = ben.locator(".part", { hasText: "Brick 2 x 2" });
  await expect(brick).toHaveAttribute("data-state", "complete");
  await expect(brick.getByLabel("Gefunden")).toHaveValue("6");

  // Ben does not overwrite the new count of Anna without knowing it.
  const count = anna.locator(".part", { hasText: "Brick 2 x 2" }).getByLabel("Gefunden");
  await brick.getByLabel("Gefunden").fill("5");
  await count.fill("4");
  await count.press("Enter");
  await expect(anna.getByRole("status")).toContainText("Gespeichert");
  await expect(ben.locator('[data-progress="missing"]')).toHaveText("3");
  await brick.getByLabel("Gefunden").press("Enter");
  await expect(brick.getByRole("alert")).toContainText("Die neue Zahl: 4.");
  await expect(brick.getByLabel("Gefunden")).toHaveValue("5");
  await brick.getByLabel("Gefunden").press("Enter");
  await expect(brick.getByRole("alert")).toBeHidden();
  await count.blur(); // the page leaves a field alone while somebody is in it
  await expect(count).toHaveValue("5");
  await count.fill("6");
  await count.press("Enter");
  await expect(brick).toHaveAttribute("data-state", "complete");

  // The rest of a figure is only the part in the chosen color.
  await anna.getByRole("button", { name: "Rest ist da" }).click();
  await expect(anna.locator('[data-color="Red"]')).toHaveText("fertig");
  await expect(anna.locator('[data-color="Yellow"]')).toHaveText("2");
});

test("a failed count is shown and can be repeated", async ({ browser }) => {
  const page = await (await browser.newContext({ storageState: session })).newPage();
  await page.goto("/sets/1/parts?color=White");
  await page.route("**/parts/*", (route) => route.abort());
  await page.getByRole("button", { name: "Alle 4" }).click();
  await expect(page.locator(".part .warn")).toBeVisible();
  await page.unroute("**/parts/*");
  await page.getByRole("button", { name: "Alle 4" }).click();
  await expect(page.locator(".part .warn")).toBeHidden();
  await expect(page.locator(".part")).toHaveAttribute("data-state", "complete");
});

test("typed numbers are not lost", async ({ browser }) => {
  const context = await browser.newContext({ storageState: session });
  const page = await context.newPage();
  await page.goto("/sets/1/parts?color=Yellow");
  await page.getByLabel("Gefunden").fill("1");
  await page.getByRole("button", { name: "Rest ist da" }).click();
  await expect(page.locator(".part .warn")).toBeVisible();
  await expect(page.locator(".part")).toHaveAttribute("data-state", "open");

  // The session ends in the meantime.
  const cookies = await context.cookies();
  await context.clearCookies();
  await page.getByRole("button", { name: "OK" }).click();
  await expect(page.locator("#expired")).toBeVisible();
  await expect(page.getByLabel("Gefunden")).toHaveValue("1");
  await context.addCookies(cookies);
  await expect(page.locator("#expired")).toBeHidden();
  await page.getByRole("button", { name: "OK" }).click();
  await expect(page.locator(".part")).toHaveAttribute("data-state", "missing");
});

test("the filter reacts to a tap, not to every key", async ({ browser }) => {
  const page = await (await browser.newContext({ storageState: session })).newPage();
  await page.goto("/?q=Burg");
  const search = page.getByRole("searchbox");
  expect(await search.evaluate((e) => getComputedStyle(e).color)).not.toBe(await search.evaluate((e) => getComputedStyle(e).backgroundColor));
  await page.getByRole("radio", { name: "Überall" }).focus();
  await page.keyboard.press("ArrowRight");
  await expect(page).toHaveURL(/\?q=Burg$/);
  await page.goto("/");
  await page.getByRole("radio", { name: "Kein Standort" }).click();
  await expect(page).toHaveURL(/location=-1/);
});

test("bulk buttons wait for counts on their way", async ({ browser }) => {
  const page = await (await browser.newContext({ storageState: session })).newPage();
  await page.goto("/sets/1/parts?color=Yellow");
  await page.route("**/parts/*", (route) => route.abort());
  await page.getByRole("button", { name: "Alle 2" }).click();
  await page.getByRole("button", { name: "Rest ist da" }).click();
  await expect(page.locator(".part .warn")).toBeVisible();
  await expect(page.locator(".part")).toHaveAttribute("data-state", "missing"); // not lost by a reload
  await page.unroute("**/parts/*");

  // A slow count must not come back after the reset.
  await page.goto("/sets/2/parts");
  await page.route("**/parts/*", async (route) => {
    await new Promise((done) => setTimeout(done, 1000));
    await route.continue();
  });
  await page.getByText("Alles auf einmal").click();
  await page.getByRole("button", { name: "Alle 5" }).click();
  await page.getByRole("button", { name: /neu beginnen/ }).click();
  await expect(page.locator(".part")).toHaveAttribute("data-state", "open");
  await page.waitForTimeout(1500);
  await page.reload();
  await expect(page.locator(".part")).toHaveAttribute("data-state", "open");
});

test("counting works without JavaScript", async ({ browser }) => {
  const page = await (await browser.newContext({ storageState: session, javaScriptEnabled: false })).newPage();
  await page.goto("/sets/1/parts?color=Yellow");
  await page.getByLabel("Gefunden").fill("1");
  await page.getByRole("button", { name: "OK" }).click();
  await expect(page).toHaveURL(/color=Yellow/);
  await expect(page.locator(".part")).toHaveAttribute("data-state", "missing");
});

async function check(page) {
  const where = page.url();
  const width = await page.evaluate(() => document.documentElement.scrollWidth - innerWidth);
  expect(width, `${where} is too wide`).toBeLessThanOrEqual(0);
  const { violations } = await new AxeBuilder({ page }).withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa", "best-practice"]).analyze();
  expect(violations.map((v) => `${v.id}: ${v.nodes[0].target}`), where).toEqual([]);
  const html = await (await page.request.get(where)).text();
  expect(HTMLHint.verify(html, rules).map((m) => `${m.line}: ${m.message}`), where).toEqual([]);
}
