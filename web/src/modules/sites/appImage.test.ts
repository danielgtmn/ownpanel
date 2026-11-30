import { describe, expect, it } from 'vitest'
import { pinnedImage, shortDigest, siteImage, validateImage } from './appImage.ts'
import type { Site } from './types.ts'

const digest = 'sha256:' + 'ab'.repeat(32)

describe('validateImage', () => {
  it('takes names of public images', () => {
    for (const name of [
      'nginx',
      'nginx:1.27',
      ' postgres:17 ',
      'ghcr.io/acme/app:1.2',
      `busybox@${digest}`,
      `busybox:1.37@${digest}`,
      'registry.example.com:5000/team/app',
    ]) {
      expect(validateImage(name), name).toBeNull()
    }
  })
  it('refuses what the server would', () => {
    for (const name of [
      '',
      'Nginx',
      '$IMAGE',
      'nginx:${TAG}',
      'oci-archive:/tmp/x.tar',
      'containers-storage:nginx',
      'docker://nginx',
      'localhost/app',
      'localhost:5000/app',
      '10.0.0.1/app',
      'scratch',
      'nginx@sha256:abc',
      'nginx latest',
    ]) {
      expect(validateImage(name), name).not.toBeNull()
    }
  })
})

describe('image helpers', () => {
  it('reads the image of app sites only', () => {
    const app = { kind: 'app', app: { image: 'nginx' } } as Site
    expect(siteImage(app)).toBe('nginx')
    expect(siteImage({ ...app, kind: 'static' } as Site)).toBe('')
    expect(siteImage({ kind: 'app', app: {} } as Site)).toBe('')
  })
  it('shortens and pins digests', () => {
    expect(shortDigest(digest)).toBe('sha256:abababababab')
    expect(pinnedImage('nginx:1.27', digest)).toBe(`nginx:1.27@${digest}`)
    expect(pinnedImage(`nginx@${'sha256:' + '00'.repeat(32)}`, digest)).toBe(`nginx@${digest}`)
  })
})
