/**
 * E2E: the chat page's soft-keyboard fit and the persisted UI scale.
 *
 * No phone is attached to the test runner. The `resizes-visual` model (iOS
 * Safari) is produced by faking `window.visualViewport` before the app loads;
 * the `resizes-content` model (Android Chrome / WebViews) needs no fake at
 * all: it is what really happens when the browser viewport shrinks, so the
 * test resizes the page viewport and lets the layout viewport follow.
 */
import "./env";
import { test, expect, type Page } from "@playwright/test";
import pg from "pg";
import { loginAsDefault } from "./helpers";

const DATABASE_URL =
  process.env.DATABASE_URL ?? "postgres://multica:multica@localhost:5432/multica?sslmode=disable";

const PHONE = { width: 390, height: 560 };
const KEYBOARD = 280;

interface FakeKeyboardWindow {
  __openKeyboard: (height: number, offsetTop?: number) => void;
}

/** Seeds a runtime, an agent and one open chat session; returns the session id. */
async function seedChatTarget(slug: string): Promise<string> {
  const client = new pg.Client(DATABASE_URL);
  await client.connect();
  try {
    const owner = await client.query(
      `SELECT m.user_id FROM workspace w
         JOIN member m ON m.workspace_id = w.id
        WHERE w.slug = $1 ORDER BY m.created_at LIMIT 1`,
      [slug],
    );
    const ownerId = owner.rows[0]?.user_id as string;
    const suffix = Date.now().toString(36);
    const runtime = await client.query(
      `INSERT INTO agent_runtime (workspace_id, name, runtime_mode, provider, status, owner_id, last_seen_at)
       SELECT id, 'Keyboard runtime', 'local', 'claude', 'online', $2, now()
         FROM workspace WHERE slug = $1 RETURNING id`,
      [slug, ownerId],
    );
    const agent = await client.query(
      `INSERT INTO agent (workspace_id, name, runtime_mode, runtime_id, status, owner_id, model)
       SELECT id, $4, 'local', $2, 'idle', $3, ''
         FROM workspace WHERE slug = $1 RETURNING id`,
      [slug, runtime.rows[0].id, ownerId, `Keyboard agent ${suffix}`],
    );
    const session = await client.query(
      `INSERT INTO chat_session (workspace_id, agent_id, creator_id, title, runtime_id, explicitly_created_at)
       SELECT id, $2, $3, 'Keyboard check', $4, now() FROM workspace WHERE slug = $1 RETURNING id`,
      [slug, agent.rows[0].id, ownerId, runtime.rows[0].id],
    );
    return session.rows[0].id as string;
  } finally {
    await client.end();
  }
}

/** Fakes the iOS-style visual viewport that shrinks without the layout one. */
async function installFakeVisualViewport(page: Page) {
  await page.addInitScript(() => {
    class FakeVisualViewport extends EventTarget {
      height = window.innerHeight;
      width = window.innerWidth;
      offsetTop = 0;
      offsetLeft = 0;
      pageTop = 0;
      pageLeft = 0;
      scale = 1;
    }
    const fake = new FakeVisualViewport();
    Object.defineProperty(window, "visualViewport", { configurable: true, get: () => fake });
    (window as unknown as FakeKeyboardWindow).__openKeyboard = (height, offsetTop = 0) => {
      fake.height = height;
      fake.offsetTop = offsetTop;
      fake.dispatchEvent(new Event("resize"));
      fake.dispatchEvent(new Event("scroll"));
    };
  });
}

const chatRoot = (page: Page) => page.getByTestId("chat-page");
const composer = (page: Page) => page.locator('[contenteditable="true"]').first();

async function openChatWithComposer(page: Page, slug: string, sessionId: string) {
  await page.goto(`/${slug}/chat?session=${sessionId}`, { waitUntil: "domcontentloaded" });
  await expect(chatRoot(page)).toBeVisible();
  await composer(page).click();
  await expect(composer(page)).toBeFocused();
}

/** The composer must sit inside the given horizontal strip of the window. */
async function expectComposerWithin(page: Page, top: number, bottom: number) {
  const box = await composer(page).boundingBox();
  expect(box).not.toBeNull();
  expect(box!.y).toBeGreaterThanOrEqual(top - 1);
  expect(box!.y + box!.height).toBeLessThanOrEqual(bottom + 1);
}

test.describe("chat mobile keyboard viewport", () => {
  test("pins the composer above the keyboard and restores when it closes (resizes-visual)", async ({
    page,
  }) => {
    await installFakeVisualViewport(page);
    const slug = await loginAsDefault(page);
    await page.setViewportSize(PHONE);
    const sessionId = await seedChatTarget(slug);
    await openChatWithComposer(page, slug, sessionId);

    await page.evaluate(() => (window as unknown as FakeKeyboardWindow).__openKeyboard(280));
    await expect(chatRoot(page)).toHaveCSS("position", "fixed");
    await expect(chatRoot(page)).toHaveCSS("bottom", "280px");
    await expect(chatRoot(page)).toHaveCSS("height", "280px");
    await expectComposerWithin(page, 0, 280);
    await page.screenshot({
      path: "test-results/chat-mobile-keyboard.png",
    });

    // A full iOS pan moves the visible strip down: the page must follow it.
    await page.evaluate(() =>
      (window as unknown as FakeKeyboardWindow).__openKeyboard(280, 280),
    );
    await expect(chatRoot(page)).toHaveCSS("bottom", "0px");
    await expect(chatRoot(page)).toHaveCSS("height", "280px");
    await expectComposerWithin(page, 280, 560);

    await page.evaluate(() => (window as unknown as FakeKeyboardWindow).__openKeyboard(560, 0));
    await expect(chatRoot(page)).not.toHaveCSS("position", "fixed");
  });

  test("pins the composer when the browser shrinks the layout viewport too (resizes-content)", async ({
    page,
  }) => {
    const slug = await loginAsDefault(page);
    await page.setViewportSize(PHONE);
    const sessionId = await seedChatTarget(slug);
    await openChatWithComposer(page, slug, sessionId);

    // Android Chrome under `interactive-widget=resizes-content`: the whole
    // layout viewport shrinks with the keyboard, so clientHeight and the
    // visual viewport both drop to the visible strip's height.
    await page.setViewportSize({ width: PHONE.width, height: KEYBOARD });
    await expect(chatRoot(page)).toHaveCSS("position", "fixed");
    await expect(chatRoot(page)).toHaveCSS("bottom", "0px");
    await expect(chatRoot(page)).toHaveCSS("height", "280px");
    await expectComposerWithin(page, 0, KEYBOARD);

    // Closing the keyboard restores the normal flow layout.
    await page.setViewportSize(PHONE);
    await expect(chatRoot(page)).not.toHaveCSS("position", "fixed");
  });

  test("keeps the two-pane desktop layout untouched", async ({ page }) => {
    await installFakeVisualViewport(page);
    const slug = await loginAsDefault(page);
    await page.setViewportSize({ width: 1000, height: 600 });
    const sessionId = await seedChatTarget(slug);
    await openChatWithComposer(page, slug, sessionId);

    // A shrink without focus never engaged; even a focused shrink must not
    // pin the desktop layout, because the fit is gated on the compact width.
    await page.evaluate(() => (window as unknown as FakeKeyboardWindow).__openKeyboard(320));
    await expect(chatRoot(page)).not.toHaveCSS("position", "fixed");
  });

  test("applies, persists and divides the keyboard fit by the UI scale", async ({ page }) => {
    await installFakeVisualViewport(page);
    await page.addInitScript(() => {
      localStorage.setItem(
        "multica_appearance",
        JSON.stringify({ state: { uiScale: 125 }, version: 0 }),
      );
    });
    const slug = await loginAsDefault(page);
    await page.setViewportSize(PHONE);
    const sessionId = await seedChatTarget(slug);
    await openChatWithComposer(page, slug, sessionId);

    // The setting lives in localStorage like the other Multica settings and
    // zooms the shared app-shell wrapper.
    await expect(page.locator("[data-ui-scale]").first()).toHaveCSS("zoom", "1.25");
    await page.reload({ waitUntil: "domcontentloaded" });
    await expect(chatRoot(page)).toBeVisible();
    await expect(page.locator("[data-ui-scale]").first()).toHaveCSS("zoom", "1.25");

    await composer(page).click();
    await page.evaluate(() => (window as unknown as FakeKeyboardWindow).__openKeyboard(280));
    // Zoom multiplies lengths: 280 real px must be written as 280 / 1.25.
    await expect(chatRoot(page)).toHaveCSS("bottom", "224px");
    await expect(chatRoot(page)).toHaveCSS("height", "224px");
  });
});
