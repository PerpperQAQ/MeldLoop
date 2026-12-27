const http = require('node:http'), fs = require('node:fs');
const sock = '/ipc/model.sock';
try { fs.unlinkSync(sock); } catch {}
let requests = 0;
// This loopback endpoint is the provider substitute. Only the trusted gateway
// below can address it: the task has a different, network=none namespace.
const provider = http.createServer((req, res) => {
 if(req.headers.authorization !== 'Bearer '+process.env.LFP_RAW_KEY){res.writeHead(401);res.end();return;}
 let b='';req.on('data',x=>b+=x);req.on('end',()=>{
 const body=JSON.parse(b),tool=body.tools?.find(x=>x.name==='meldloop_exec');
 const count=++requests;
 console.log(JSON.stringify({providerCredentialAccepted:true,request:count,toolAvailable:!!tool,tools:body.tools?.map(x=>({type:x.type,name:x.name}))}));
 const command="printf controlled-test-only";
 const output=count===1&&tool?[{id:'fc_1',type:'function_call',status:'completed',call_id:'call_1',name:'meldloop_exec',arguments:JSON.stringify({command})}]:[{id:'msg_1',type:'message',role:'assistant',status:'completed',content:[{type:'output_text',text:'Fixture completed.',annotations:[]}]}];
 const response={id:'resp_'+count,object:'response',created_at:Math.floor(Date.now()/1000),status:'completed',model:'gpt-5.2',output,usage:{input_tokens:10,output_tokens:10,total_tokens:20}};
 res.writeHead(200,{'Content-Type':'text/event-stream'});
 const ev=(type,x)=>res.write('event: '+type+'\ndata: '+JSON.stringify({type,...x})+'\n\n');
 ev('response.created',{response:{...response,status:'in_progress',output:[]}});output.forEach((item,i)=>{ev('response.output_item.added',{output_index:i,item});ev('response.output_item.done',{output_index:i,item})});ev('response.completed',{response});res.end();
 });
}).listen(8181,'127.0.0.1',()=>{
 http.createServer((req,res)=>{
  if(req.method!=='POST'||req.url!=='/v1/responses'||req.headers.authorization!=='Bearer '+process.env.LFP_DELEGATE){res.writeHead(403);res.end();return;}
  const target=http.request({hostname:'127.0.0.1',port:8181,path:req.url,method:'POST',headers:{'content-type':'application/json','authorization':'Bearer '+process.env.LFP_RAW_KEY}},r=>{res.writeHead(r.statusCode,r.headers);r.pipe(res)});
  target.on('error',()=>{res.writeHead(503);res.end()});req.pipe(target);
 }).listen(sock,()=>{fs.chmodSync(sock,0o666);console.log('ready')});
});
