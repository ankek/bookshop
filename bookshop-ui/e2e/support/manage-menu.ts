import { Page } from '@playwright/test';

export type ManageItem = 'edit-metadata' | 'cover-open' | 'fetch-open' | 'delete-open';

/** The book-detail "Manage" menu button (label differs per locale). */
export function manageButton(page: Page) {
  return page.getByTestId('manage-trigger');
}

/** Opens the Manage menu with a click. */
export async function openManage(page: Page) {
  await manageButton(page).click();
}

/** Opens the Manage menu and clicks one of its items. */
export async function chooseManage(page: Page, item: ManageItem) {
  await openManage(page);
  await page.getByTestId(item).click();
}
