import { afterEach, describe, expect, it } from 'vitest'
import { cleanup, render, screen } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import i18next from 'i18next'
import { RunCard } from './RunCard'
import type { RunSummary } from '../../types/api'

afterEach(async () => {
  cleanup()
  await i18next.changeLanguage('en')
})

describe('OperatorPanel', () => {
  // [F1224-617]
  it("run history knows the operators' words", async () => {
    const operatorRun = (error_code: string, capability: string): RunSummary => ({
      id: 'r1',
      trigger_type: 'operator',
      status: 'failed',
      error_code,
      started_at: '2026-12-26T02:10:00.123Z',
      step_count: 1,
      models: ['claude-haiku-5-5'],
      cost_micro_usd: 1312,
      cost_complete: true,
      actions: [{ capability, status: 'executed' }],
      steps: [],
    })
    const show = (run: RunSummary) => {
      cleanup()
      render(
        <MemoryRouter>
          <RunCard run={run} />
        </MemoryRouter>,
      )
    }
    const has = (text: string) => screen.queryByText(text, { exact: true }) !== null
    const cases = [
      {
        lng: 'zh-TW',
        trigger: '操作員',
        knowledge: '提出知識提案：已執行',
        playbook: '提出做事慣例提案：已執行',
        budget: '操作員今天的花費到上限了（daily_budget_exceeded）',
        reasons: {
          unusable_reply: '模型的回答格式不對（unusable_reply）',
          read_failed: '讀不到要整理的資料（read_failed）',
          write_failed: '提案沒有存成功（write_failed）',
          state_unavailable: '讀寫操作員的狀態失敗（state_unavailable）',
          internal_error: '程式發生錯誤（internal_error）',
        },
      },
      {
        lng: 'en',
        trigger: 'Operator',
        knowledge: 'Propose knowledge: done',
        playbook: 'Propose a playbook: done',
        budget: "The operators reached today's spending limit (daily_budget_exceeded)",
        reasons: {
          unusable_reply: "The model's answer was not in the expected format (unusable_reply)",
          read_failed: 'The data to work on could not be read (read_failed)',
          write_failed: 'A proposal could not be saved (write_failed)',
          state_unavailable: "The operator's state could not be read or saved (state_unavailable)",
          internal_error: 'The program hit an error (internal_error)',
        },
      },
    ]
    for (const c of cases) {
      await i18next.changeLanguage(c.lng)
      show(operatorRun('daily_budget_exceeded', 'propose_knowledge'))
      expect(screen.getByRole('heading').textContent?.endsWith(` · ${c.trigger}`)).toBe(true)
      expect(has(c.knowledge)).toBe(true)
      expect(has(c.budget)).toBe(true)
      for (const [code, text] of Object.entries(c.reasons)) {
        show(operatorRun(code, 'propose_playbook'))
        expect(has(text), code).toBe(true)
        expect(has(c.playbook)).toBe(true)
      }
    }
  })
})
