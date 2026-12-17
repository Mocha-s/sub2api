import { describe, expect, it } from 'vitest'
import en from '../locales/en'
import zh from '../locales/zh'
import { billingModeTranslationKeys } from '@/utils/taskLog'

const taskTypes = ['video', 'image', 'batch_image'] as const
const locales = { en, zh }

describe('task log translations', () => {
  it.each(Object.entries(locales))('%s labels all task types and billing modes', (locale, messages) => {
    const taskLogs = messages.taskLogs
    expect(taskLogs.batchCost, `${locale} batch cost explanation`).toEqual(expect.any(String))
    expect(taskLogs.batchCost.trim()).not.toBe('')
    expect(taskLogs.batchCost).not.toBe('taskLogs.batchCost')

    for (const type of taskTypes) {
      expect(taskLogs.types[type], `${locale} task type ${type}`).toEqual(expect.any(String))
      expect(taskLogs.types[type].trim()).not.toBe('')
    }

    for (const [mode, path] of Object.entries(billingModeTranslationKeys)) {
      const [, , key] = path.split('.')
      expect(taskLogs.modes[key], `${locale} billing mode ${mode}`).toEqual(expect.any(String))
      expect(taskLogs.modes[key].trim()).not.toBe('')
      expect(taskLogs.modes[key]).not.toBe(path)
    }
  })
})
