// Deterministic Responses API substitute. Never contacts a real model service.
'use strict';
const http=require('node:http'),fs=require('node:fs');
const plan=JSON.parse(fs.readFileSync('/plan.json','utf8'));let count=0,offset=0,session='';
function findSession(v){
 if(typeof v==='string'){try{return findSession(JSON.parse(v))}catch{return ''}}
 if(!v||typeof v!=='object')return '';
 if(v.session_id&&v.running===true)return v.session_id;
 for(const x of Object.values(v).reverse()){const s=findSession(x);if(s)return s}return '';
}
const provider=http.createServer((req,res)=>{
 if(req.headers.authorization!=='Bearer '+process.env.LFP_RAW_KEY){res.writeHead(401);res.end();return}
 let raw='';req.on('data',c=>{raw+=c;if(raw.length>4*1024*1024)req.destroy()});req.on('end',()=>{
  const body=JSON.parse(raw);session=findSession(body.input)||session;
  if(++count>64){res.writeHead(429);res.end();return}
  let step=plan[offset],poll=false;
  if(step?.name==='__poll'){
   const last=(body.input||[]).filter(x=>x.type==='function_call_output').at(-1);
   const running=findSession(last?.output);
   if(running){poll=true;step={name:'meldloop_write_stdin',args:{session_id:running,input:'',yield_ms:500}}}
   else step=plan[++offset];
  }
  if(!poll)offset++;
  const outputs=(body.input||[]).filter(x=>x.type==='function_call_output').map(x=>({call_id:x.call_id,output:x.output}));
  console.log(JSON.stringify({providerCredentialAccepted:true,request:count,requested_tool:step?.name,poll,tools:body.tools?.map(x=>({type:x.type,name:x.name})),outputs}));
  let output;
  if(step){const args=JSON.parse(JSON.stringify(step.args).replaceAll('SESSION_FROM_PREVIOUS',session));output=[{id:'fc_'+count,type:'function_call',status:'completed',call_id:'call_'+count,name:step.name,arguments:JSON.stringify(args)}]}
  else output=[{id:'msg_'+count,type:'message',role:'assistant',status:'completed',content:[{type:'output_text',text:'Deterministic sequence finished.',annotations:[]}]}];
  const response={id:'resp_'+count,object:'response',created_at:Math.floor(Date.now()/1000),status:'completed',model:'gpt-5.2',output,usage:{input_tokens:10,output_tokens:10,total_tokens:20}};
  res.writeHead(200,{'Content-Type':'text/event-stream'});const ev=(type,x)=>res.write('event: '+type+'\ndata: '+JSON.stringify({type,...x})+'\n\n');
  ev('response.created',{response:{...response,status:'in_progress',output:[]}});output.forEach((item,i)=>{ev('response.output_item.added',{output_index:i,item});ev('response.output_item.done',{output_index:i,item})});ev('response.completed',{response});res.end();
 });
}).listen(8181,'127.0.0.1',()=>{
 http.createServer((req,res)=>{
  if(req.method!=='POST'||req.url!=='/v1/responses'||req.headers.authorization!=='Bearer '+process.env.LFP_DELEGATE){res.writeHead(403);res.end();return}
  const dest=http.request({hostname:'127.0.0.1',port:8181,path:req.url,method:'POST',headers:{'content-type':'application/json',authorization:'Bearer '+process.env.LFP_RAW_KEY}},r=>{res.writeHead(r.statusCode,r.headers);r.pipe(res)});
  dest.on('error',()=>{res.writeHead(503);res.end()});req.pipe(dest);
 }).listen('/ipc/model.sock',()=>{fs.chmodSync('/ipc/model.sock',0o666);console.log('ready')});
});
