import { describe, expect, it } from 'vitest'
import { readPerception } from './perception'

const example = {
  codes: [{ format: 'ean_13', value: '4710088412348' }],
  text: ['淨重 500 g'],
  entities: [{ name: '燕麥片', basis: 'label' }],
  uncertainty: ['有效日期反光,看不清楚'],
}

describe('readPerception', () => {
  // [F1224-587]
  it('keeps only what has the agreed shape', () => {
    expect(readPerception(example)).toEqual(example)
    expect(
      readPerception({
        codes: [
          7,
          null,
          { format: 'qr_code' },
          { format: 'qr_code', value: '' },
          { format: 'qr_code', value: 5 },
          { value: 'no format' },
          { format: '', value: 'empty format' },
          { format: 'aztec', value: 'AZ' },
          { format: 'ean_13', value: '4710088412348', extra: true },
        ],
        text: ['留', '', 3, null, '下'],
        entities: [
          'x',
          { basis: 'label' },
          { name: '', basis: 'label' },
          { name: '甲', basis: 'guess' },
          { name: '乙' },
          { name: '丙', basis: 'code' },
        ],
        uncertainty: 'not a list',
      }),
    ).toEqual({
      codes: [
        { format: 'aztec', value: 'AZ' },
        { format: 'ean_13', value: '4710088412348' },
      ],
      text: ['留', '下'],
      entities: [
        { name: '甲', basis: 'appearance' },
        { name: '乙', basis: 'appearance' },
        { name: '丙', basis: 'code' },
      ],
      uncertainty: [],
    })
  })

  // [F1224-588]
  it('is nothing when there is nothing', () => {
    for (const value of [
      undefined,
      null,
      'codes',
      [],
      [example],
      {},
      { codes: [], text: [], entities: [], uncertainty: [] },
      { codes: [{ format: 'qr_code', value: '' }], text: [''], entities: [{ name: '' }], uncertainty: [1] },
    ]) {
      expect(readPerception(value), JSON.stringify(value)).toBeNull()
    }
  })
})
