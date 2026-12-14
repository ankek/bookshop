import { expect, test as setup } from '@playwright/test';

import { ADMIN, STORAGE_STATE } from './support/env';

/**
 * First run.
 *
 * This is a project dependency rather than an ordinary spec because it can
 * only ever happen once: the setup route closes for good the moment an
 * administrator exists. Every later spec reuses the session it saves.
 */
setup('creates the administrator and signs in as them', async ({ page }) => {
  await page.goto('/');

  // A fresh installation must not offer a login form no account can satisfy.
  await expect(page).toHaveURL(/\/setup$/);
  await expect(page.getByRole('heading', { name: 'Set up BookShop' })).toBeVisible();

  await page.getByLabel('Username').fill(ADMIN.username);
  // The hint under each field lives inside its <label>, so it is part of the
  // input's accessible name: the password field is named "Password At least 8
  // characters." An anchored pattern is what separates it from "Confirm
  // password" without hard-coding the hint.
  await page.getByLabel(/^Password/).fill(ADMIN.password);
  await page.getByLabel('Confirm password').fill(ADMIN.password);
  await page.getByRole('button', { name: 'Create administrator' }).click();

  // Setup signs the new administrator straight in and sends them to the one
  // thing an empty installation needs next.
  await expect(page).toHaveURL(/\/libraries\/new$/);
  await expect(page.getByRole('heading', { name: 'Add a library' })).toBeVisible();

  await page.context().storageState({ path: STORAGE_STATE });
});

setup('closes the setup screen once an administrator exists', async ({ page }) => {
  await page.goto('/setup');
  await expect(page).toHaveURL(/\/login$/);
});
