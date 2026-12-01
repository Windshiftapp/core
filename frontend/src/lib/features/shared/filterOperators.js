/** Shared operator definitions for dynamic field filters. */

export const booleanOptions = [
  { value: 'true', label: 'True' },
  { value: 'false', label: 'False' },
];

const nullOperators = [
  { value: 'IS NULL', label: 'is empty' },
  { value: 'IS NOT NULL', label: 'is not empty' },
];

const withNullOperators = (operators) => [...operators, ...nullOperators];

export const operatorsByType = {
  text: withNullOperators([
    { value: '=', label: 'equals' },
    { value: '!=', label: 'does not equal' },
    { value: '~', label: 'contains' },
  ]),
  number: withNullOperators([
    { value: '=', label: 'equals' },
    { value: '!=', label: 'does not equal' },
    { value: '<', label: 'less than' },
    { value: '<=', label: 'less than or equal' },
    { value: '>', label: 'greater than' },
    { value: '>=', label: 'greater than or equal' },
  ]),
  date: withNullOperators([
    { value: '=', label: 'on' },
    { value: '!=', label: 'not on' },
    { value: '<', label: 'before' },
    { value: '<=', label: 'on or before' },
    { value: '>', label: 'after' },
    { value: '>=', label: 'on or after' },
  ]),
  enum: withNullOperators([
    { value: '=', label: 'is' },
    { value: '!=', label: 'is not' },
    { value: 'IN', label: 'is one of' },
    { value: 'NOT IN', label: 'is not one of' },
  ]),
  select: withNullOperators([
    { value: '=', label: 'is' },
    { value: '!=', label: 'is not' },
    { value: 'IN', label: 'is one of' },
    { value: 'NOT IN', label: 'is not one of' },
  ]),
  multiselect: withNullOperators([
    { value: '=', label: 'is' },
    { value: '!=', label: 'is not' },
    { value: 'IN', label: 'is one of' },
    { value: 'NOT IN', label: 'is not one of' },
  ]),
  multi_milestone: withNullOperators([
    { value: '=', label: 'is' },
    { value: '!=', label: 'is not' },
    { value: 'IN', label: 'is one of' },
    { value: 'NOT IN', label: 'is not one of' },
  ]),
  boolean: withNullOperators([{ value: '=', label: 'is' }]),
  user: withNullOperators([
    { value: '=', label: 'is' },
    { value: '!=', label: 'is not' },
    { value: 'IN', label: 'is one of' },
    { value: 'NOT IN', label: 'is not one of' },
  ]),
  textarea: withNullOperators([
    { value: '=', label: 'equals' },
    { value: '!=', label: 'does not equal' },
    { value: '~', label: 'contains' },
  ]),
  reference: withNullOperators([
    { value: '=', label: 'is' },
    { value: '!=', label: 'is not' },
    { value: 'IN', label: 'is one of' },
    { value: 'NOT IN', label: 'is not one of' },
  ]),
  identifier: withNullOperators([
    { value: '=', label: 'equals' },
    { value: '!=', label: 'does not equal' },
    { value: 'IN', label: 'is one of' },
    { value: 'NOT IN', label: 'is not one of' },
  ]),
};

export function isMultiValueOperator(operator) {
  return operator === 'IN' || operator === 'NOT IN';
}

export function isNullOperator(operator) {
  return operator === 'IS NULL' || operator === 'IS NOT NULL';
}

/**
 * Whether a row carries the operand its operator needs. Null operators take
 * none; IN/NOT IN take a list (or a comma-separated draft). `false` and `0`
 * are values, not empty input.
 */
export function filterRowHasOperand(row) {
  if (!row) return false;
  if (isNullOperator(row.operator)) return true;
  if (isMultiValueOperator(row.operator)) {
    if (row.values?.length) return true;
    // Match the serializer's tokenization: a draft of "," has no values.
    return (
      String(row.value ?? '')
        .split(',')
        .map((value) => value.trim())
        .filter(Boolean).length > 0
    );
  }
  return row.value !== '' && row.value !== null && row.value !== undefined;
}

/**
 * Whether a builder row expresses a condition that can be applied: it needs a
 * field, plus either a value (single or multi) or a null operator, which takes
 * no value.
 */
export function isFilterRowActive(row) {
  return Boolean(row?.field) && filterRowHasOperand(row);
}
