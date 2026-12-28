import assert from 'node:assert/strict'
import test from 'node:test'
import { navigate, newBrowser, recordDirectory } from '../src/browser.ts'

const directory = path => ({ path, entries: [] })
function delayed() {
  let resolve, reject
  const promise = new Promise((success, failure) => { resolve = success; reject = failure })
  return { promise, resolve, reject }
}

test('slow directory responses cannot replace newer navigation or errors', async () => {
  const browser = newBrowser()
  recordDirectory(browser, directory('/home'))
  const old = delayed()
  const pendingOld = navigate(browser, () => old.promise)
  assert.equal(browser.loading, true)
  const next = delayed()
  const pendingNext = navigate(browser, () => next.promise)
  next.resolve(directory('/new'))
  await pendingNext
  old.resolve(directory('/old'))
  await pendingOld
  assert.equal(browser.directory.path, '/new')
  assert.deepEqual(browser.history, ['/home', '/new'])
  assert.equal(browser.loading, false)

  const staleError = delayed()
  const staleRequest = navigate(browser, () => staleError.promise)
  await navigate(browser, async () => directory('/latest'))
  staleError.reject(new Error('stale server error'))
  await staleRequest
  assert.equal(browser.error, '')
  assert.equal(browser.directory.path, '/latest')
})

test('slow tab remains independent while another tab and local pane update', async () => {
  const first = newBrowser(), second = newBrowser(), local = newBrowser()
  recordDirectory(first, directory('/first'))
  recordDirectory(second, directory('/second'))
  recordDirectory(local, directory('/local'))
  const slow = delayed()
  const pending = navigate(first, () => slow.promise)
  // While the first tab waits, the active tab and local pane remain usable.
  await navigate(second, async () => directory('/second/new'))
  await navigate(local, async () => directory('/local/new'))
  assert.equal(first.loading, true)
  assert.equal(second.directory.path, '/second/new')
  assert.equal(local.directory.path, '/local/new')
  slow.resolve(directory('/first/new'))
  await pending
  assert.equal(first.directory.path, '/first/new')
  assert.equal(second.directory.path, '/second/new')
  assert.equal(local.directory.path, '/local/new')
})

test('failed navigation preserves the last successful listing and resets loading', async () => {
  const browser = newBrowser()
  recordDirectory(browser, directory('/existing'))
  await navigate(browser, async () => { throw new Error('permission denied') })
  assert.equal(browser.directory.path, '/existing')
  assert.match(browser.error, /permission denied/)
  assert.equal(browser.loading, false)
  const pending = delayed()
  const request = navigate(browser, () => pending.promise)
  browser.request++ // Closing the owning tab invalidates outstanding requests.
  pending.resolve(directory('/closed'))
  await request
  assert.equal(browser.directory.path, '/existing')
})
