// Opens every page of the admin UI in a real browser, against a Honeycomb that
// is installed and running, and fails if one of them breaks: a script error,
// an error in the console, an answer of 500 or more, or a page with no heading.
// A last pass uses a phone-sized window.
//
//   node tests/pages.cjs http://127.0.0.1:18080 <admin password>
//
// PW_CHANNEL=chrome uses the installed Chrome; SHOTS=<folder> keeps pictures.
const { chromium } = require('playwright');

const [base, password] = process.argv.slice(2);
const shots = process.env.SHOTS;

// Pages in menu order. A page missing from the menu fails the test.
const expected = [
  'dashboard', 'monitor', 'usage',
  'bridges', 'calls', 'push',
  'users', 'signin', 'me',
  'swarm', 'ai', 'tools',
  'backups', 'updates', 'proxy', 'settings', 'advanced',
];

async function main() {
  const browser = await chromium.launch(process.env.PW_CHANNEL ? { channel: process.env.PW_CHANNEL } : {});
  const page = await browser.newPage({ viewport: { width: 1280, height: 900 }, deviceScaleFactor: shots ? 2 : 1 });
  const problems = [];
  let at = 'sign-in';
  page.on('pageerror', (e) => problems.push(`${at}: script error: ${e.message}`));
  // A refused request also logs to the console; the answers are judged below.
  page.on('console', (m) => {
    if (m.type() === 'error' && !m.text().startsWith('Failed to load resource')) problems.push(`${at}: ${m.text()}`);
  });
  page.on('response', (r) => {
    if (r.status() >= 500) problems.push(`${at}: ${r.status()} from ${new URL(r.url()).pathname}`);
  });

  await page.goto(base);
  await page.getByLabel('Admin password').fill(password);
  await page.getByRole('button', { name: 'Sign in as admin' }).click();
  await page.locator('#menu').waitFor();

  const links = await page.locator('#menu a').evaluateAll((a) => a.map((x) => x.getAttribute('href').slice(1)));
  if (links.join() !== expected.join()) problems.push(`the menu has ${links.join()}`);

  // Some pages keep asking for news, so the network never goes quiet.
  const settle = async () => {
    await page.waitForLoadState('networkidle', { timeout: 5000 }).catch(() => {});
    await page.waitForTimeout(500);
  };
  const open = async (id, size = '') => {
    at = id;
    await page.evaluate((hash) => (location.hash = hash), id);
    await settle();
    if (!(await page.locator('main h1').count())) problems.push(`${id}: no heading`);
    if (shots) await page.screenshot({ path: `${shots}/${size}${id}.png`, fullPage: true });
  };

  for (const id of links) await open(id);

  await page.setViewportSize({ width: 360, height: 780 });
  await open('dashboard', 'phone-');
  at = 'phone menu';
  if (await page.locator('#menu').isVisible()) problems.push('phone: the menu is open before it is asked for');
  await page.getByRole('button', { name: 'Menu', exact: true }).click();
  if (shots) await page.screenshot({ path: `${shots}/phone-menu.png` });
  await page.locator('#menu a[href="#bridges"]').click();
  await settle();
  if (await page.locator('#menu').isVisible()) problems.push('phone: the menu stays open after choosing a page');
  if (shots) await page.screenshot({ path: `${shots}/phone-bridges.png` });
  for (const id of links) {
    await open(id, 'phone-');
    const over = await page.evaluate(() => document.documentElement.scrollWidth - window.innerWidth);
    if (over > 1) problems.push(`${id}: ${over}px too wide for a phone`);
  }

  await browser.close();
  if (problems.length) {
    console.error(problems.join('\n'));
    process.exit(1);
  }
  console.log(`All ${links.length} pages opened, on a desktop and on a phone.`);
}

main().catch((e) => {
  console.error(e);
  process.exit(1);
});
