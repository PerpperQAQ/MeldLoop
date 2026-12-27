// PID 1, mounted read-only; root solely supervises a UID/GID 1000 command.
// No credentials, network, Docker socket, journal or model workspace are mounted.
// Controller stdin EOF exits PID 1, terminating the entire PID namespace,
// including setsid/detached descendants. Do not replace this with a watchdog.
'use strict';
const {spawn} = require('node:child_process');
const readline = require('node:readline');
let child = null, started = false, sequence = 0, output = '', exitCode = null;
const LIMIT = 1024 * 1024;
function send(value, done) {
  process.stdout.write(JSON.stringify(value) + '\n', done);
}
function stop(code = 137) { process.exit(code); }
process.stdout.on('error', () => stop());
process.stdin.on('error', () => stop());
process.on('SIGTERM', () => stop(143));
process.on('SIGINT', () => stop(130));
process.on('uncaughtException', () => stop());
if (process.pid !== 1 || process.getuid() !== 0) stop();
const lines = readline.createInterface({input: process.stdin, crlfDelay: Infinity});
lines.on('close', () => stop());
lines.on('line', line => {
  if (line.length > 256 * 1024) return stop();
  let packet; try { packet = JSON.parse(line); } catch { return stop(); }
  if (!Number.isSafeInteger(packet.seq) || packet.seq !== sequence + 1) return stop();
  sequence = packet.seq;
  if (packet.action === 'stop') return stop(143);
  if (packet.action === 'start') {
    if (started || typeof packet.command !== 'string' || packet.command.length > 65536) return stop();
    if (!Number.isInteger(packet.timeout_ms) || packet.timeout_ms < 100 || packet.timeout_ms > 120000) return stop();
    started = true;
    setTimeout(() => send({event: 'exited', seq: sequence, exit_code: 124, output}, () => stop(124)), packet.timeout_ms);
    const patch = packet.kind === 'patch';
    if (packet.kind !== 'exec' && !patch) return stop();
    child = spawn(patch ? 'git' : 'sh', patch ? ['apply', '--recount', '--whitespace=nowarn', '-'] : ['-c', packet.command], {
      cwd: '/workspace', uid: 1000, gid: 1000, detached: true,
      env: {PATH: '/usr/local/bin:/usr/bin:/bin', HOME: '/home/node', USER: 'node', LOGNAME: 'node', LANG: 'C.UTF-8'},
      stdio: ['pipe', 'pipe', 'pipe'],
    });
    const consume = chunk => {
      output += chunk.toString('utf8');
      if (Buffer.byteLength(output) > LIMIT) stop();
    };
    child.stdout.on('data', consume); child.stderr.on('data', consume);
    child.stdin.on('error', () => {});
    child.on('error', () => stop());
    child.on('spawn', () => {
      send({event: 'started', seq: packet.seq, pid: child.pid});
      if (patch) child.stdin.end(packet.command);
    });
    // Use exit, not close: descendants retaining stdio cannot keep PID 1 alive.
    child.on('exit', (code, signal) => {
      exitCode = code === null ? 128 : code;
      send({event: 'exited', seq: sequence, exit_code: exitCode, signal, output}, () => stop(0));
    });
  } else if (packet.action === 'poll' || packet.action === 'stdin') {
    if (!started || !child || exitCode !== null) return stop();
    if (packet.action === 'stdin') {
      if (typeof packet.text !== 'string' || packet.text.length > 65536 || child.stdin.destroyed) return stop();
      child.stdin.write(packet.text);
      if (packet.close === true) child.stdin.end();
    }
    send({event: 'ack', seq: packet.seq, output}); output = '';
  } else stop();
});
send({event: 'ready'});
