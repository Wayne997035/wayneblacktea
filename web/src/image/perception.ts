import type { EntityBasis, Perception } from '../types/presence'

// [F1224-587] What was seen in an attached image, narrowed field by field:
// anything of another shape is dropped, the rest keeps the server's order.

const asRecord = (value: unknown): Record<string, unknown> =>
  typeof value === 'object' && value !== null ? (value as Record<string, unknown>) : {}
const asList = (value: unknown): unknown[] => (Array.isArray(value) ? value : [])
const isFilled = (value: unknown): value is string => typeof value === 'string' && value !== ''
/** An unknown basis is read as the weakest one. */
const toBasis = (value: unknown): EntityBasis => (value === 'code' || value === 'label' ? value : 'appearance')

/** null: there is nothing to show. */
export function readPerception(value: unknown): Perception | null {
  const raw = asRecord(value)
  const perception: Perception = {
    codes: asList(raw.codes).flatMap((item) => {
      const { format, value: content } = asRecord(item)
      return isFilled(format) && isFilled(content) ? [{ format, value: content }] : []
    }),
    text: asList(raw.text).filter(isFilled),
    entities: asList(raw.entities).flatMap((item) => {
      const { name, basis } = asRecord(item)
      return isFilled(name) ? [{ name, basis: toBasis(basis) }] : []
    }),
    uncertainty: asList(raw.uncertainty).filter(isFilled),
  }
  return Object.values(perception).some((list) => list.length > 0) ? perception : null
}
