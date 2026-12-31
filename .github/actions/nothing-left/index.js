// SPDX-License-Identifier: BSD-3-Clause
// GitHub ends the steps of a job in the reverse order, so the end of a step before the action is after the action's.
'use strict'
const { execFileSync } = require('node:child_process')
const fs = require('node:fs')

if (process.env.STATE_started) {
  const files = fs.readdirSync(process.env.RUNNER_TEMP).filter(name => name.startsWith('tyto-'))
  const programs = execFileSync('ps', ['-eo', 'args'], { encoding: 'utf8' }).split('\n')
    .filter(args => args.includes(`${process.env.RUNNER_TEMP}/tyto-`))
  if (files.length + programs.length > 0) {
    console.log(`::error::the action left ${files.length} directories and ${programs.length} processes`)
    process.exitCode = 1
  }
} else {
  fs.appendFileSync(process.env.GITHUB_STATE, 'started=yes\n')
}
