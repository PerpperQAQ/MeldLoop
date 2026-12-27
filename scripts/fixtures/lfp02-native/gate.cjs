const fs = require('node:fs');
let input='';process.stdin.on('data',x=>input+=x);process.stdin.on('end',()=>{fs.appendFileSync('/workspace/hook-events.jsonl',input+'\n');console.error('fixture authority unavailable');process.exit(Number(process.env.LFP_HOOK_EXIT))});
