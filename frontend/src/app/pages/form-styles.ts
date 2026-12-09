/** Field styling shared by the authentication forms so their borders, focus and error states stay identical. */
const FIELD_CLASSES =
  'mt-1.5 block w-full rounded-xl border border-field-border bg-surface px-3.5 py-2.5 text-sm text-foreground shadow-sm transition-colors placeholder:text-muted focus-visible:border-primary focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-ring';

const INPUT_ERROR_CLASSES = 'border-danger';

/** Password fields reserve space for the visibility toggle button on the right. */
const PASS_EXTRA_CLASSES = 'pr-11';

export function fieldClasses(invalid: boolean): string {
  return invalid ? `${FIELD_CLASSES} ${INPUT_ERROR_CLASSES}` : FIELD_CLASSES;
}

export function passwordFieldClasses(invalid: boolean): string {
  return `${fieldClasses(invalid)} ${PASS_EXTRA_CLASSES}`;
}
