// Splits the key for typing it into an app by hand into groups of four.
export function groupSecret(secret: string): string {
  return secret.replace(/\s+/g, '').match(/.{1,4}/g)?.join(' ') ?? ''
}

// Draws the QR code's dark squares as one path: each run of dark squares in a row becomes one rectangle.
export function qrPath(rows: string[]): string {
  const parts: string[] = []
  rows.forEach((row, y) => {
    let x = 0
    while (x < row.length) {
      if (row[x] !== '1') {
        x++
        continue
      }
      const start = x
      while (x < row.length && row[x] === '1') x++
      parts.push(`M${start} ${y}h${x - start}v1h${start - x}z`)
    }
  })
  return parts.join('')
}
