'use strict';
// PID 1: the controller is the sole owner of stdin. EOF ends the PID namespace.
// Provider credentials never enter this process. The model cannot select an URL.
const http = require('node:http');
const readline = require('node:readline');
const {spawn} = require('node:child_process');
if (process.pid !== 1 || process.getuid() !== 1000) process.exit(74);
let child, seq = 0;
const pending = new Map();
function emit(m) { process.stdout.write(JSON.stringify(m) + '\n'); }
function end() { process.exit(0); }
process.on('SIGTERM', end);
process.on('SIGINT', end);
process.on('uncaughtException', () => process.exit(70));
http.createServer((req, res) => {
  if (req.method !== 'POST' || req.url !== '/v1/responses' || pending.size >= 2) {
    res.writeHead(403); res.end(); return;
  }
  let size = 0, chunks = [];
  req.on('data', b => { size += b.length; if (size > 4*1024*1024) req.destroy(); else chunks.push(b); });
  req.on('end', () => {
    const id = String(++seq);
    const timer = setTimeout(() => { pending.delete(id); res.writeHead(504); res.end(); }, 90000);
    pending.set(id, {res, timer});
    emit({kind:'provider', id, body:Buffer.concat(chunks).toString('base64')});
  });
}).listen(4242, '127.0.0.1', () => {
  child = spawn('codex', ['app-server', '--stdio'], {stdio:['pipe','pipe','inherit']});
  readline.createInterface({input:child.stdout}).on('line', line => {
    if (line.length > 8*1024*1024) process.exit(71);
    emit({kind:'rpc', message:JSON.parse(line)});
  });
  child.on('exit', end);
  emit({kind:'ready'});
});
readline.createInterface({input:process.stdin}).on('line', line => {
  if (line.length > 16*1024*1024) process.exit(72);
  const m = JSON.parse(line);
  if (m.kind === 'rpc' && child) child.stdin.write(JSON.stringify(m.message)+'\n');
  else if (m.kind === 'provider' && pending.has(m.id)) {
    const {res,timer} = pending.get(m.id); pending.delete(m.id); clearTimeout(timer);
    res.writeHead(m.status, {'content-type':m.content_type || 'application/json'});
    res.end(Buffer.from(m.body || '', 'base64'));
  } else process.exit(73);
}).on('close', end);
