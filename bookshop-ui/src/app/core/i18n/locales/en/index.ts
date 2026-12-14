import admin from './admin.json';
import app from './app.json';
import archivesDetail from './archives-detail.json';
import archivesForm from './archives-form.json';
import archivesHealth from './archives-health.json';
import audit from './audit.json';
import books from './books.json';
import common from './common.json';
import duplicates from './duplicates.json';
import duplicatesCopies from './duplicates-copies.json';
import duplicatesHealth from './duplicates-health.json';
import formats from './formats.json';
import logs from './logs.json';
import metadata from './metadata.json';
import opds from './opds.json';
import readstatus from './readstatus.json';
import watch from './watch.json';

export type Catalog = Readonly<Record<string, string>>;

/** Every namespace, by file name. Parity checks run per namespace; later tasks only edit the JSON. */
export const EN_NAMESPACES: Readonly<Record<string, Catalog>> = {
  common,
  watch,
  opds,
  readstatus,
  audit,
  logs,
  formats,
  metadata,
  app,
  books,
  admin,
  'archives-form': archivesForm,
  'archives-detail': archivesDetail,
  'archives-health': archivesHealth,
  duplicates,
  'duplicates-copies': duplicatesCopies,
  'duplicates-health': duplicatesHealth,
};

/** One flat key space; each feature owns a file so UI work in parallel never conflicts. */
export const EN: Catalog = Object.assign({}, ...Object.values(EN_NAMESPACES));
