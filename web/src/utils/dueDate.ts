// [F1224-324] One overdue rule for the task list and the calendar. A due date at
// exact UTC midnight is how a date without a time is stored: it lasts until that
// day ends in Taipei (no daylight saving, so the offset is fixed). Any other
// instant is a real deadline.

const DAY_MS = 86_400_000
const TAIPEI_OFFSET_MS = 8 * 3_600_000

const isAllDay = (dueMs: number) => dueMs % DAY_MS === 0

/** True once the due date has passed. An unreadable date is never overdue. */
export function isPastDue(due: string, now: Date = new Date()): boolean {
  const ms = Date.parse(due)
  if (isAllDay(ms)) return now.getTime() >= ms + DAY_MS - TAIPEI_OFFSET_MS
  return now.getTime() > ms
}

/** True while the due date is still ahead. An unreadable date is never upcoming. */
export function isUpcoming(due: string, now: Date = new Date()): boolean {
  const ms = Date.parse(due)
  if (isAllDay(ms)) return now.getTime() < ms + DAY_MS - TAIPEI_OFFSET_MS
  return now.getTime() < ms
}

/** The "YYYY-MM-DD" calendar day in Taipei at `now`. */
export function taipeiDay(now: Date = new Date()): string {
  return new Date(now.getTime() + TAIPEI_OFFSET_MS).toISOString().slice(0, 10)
}
