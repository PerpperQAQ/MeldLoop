import {useEffect,useState} from "react";

// Keep one request in flight per open view. Clear the last authorized result on failure.
export function useProjectSnapshot(api,path,revision) {
  const [result,setResult]=useState({data:null,error:""});
  useEffect(()=>{
    let live=true,timer;
    async function load(){
      try{
        const data=await api(path);
        if(live)setResult({data,error:""});
      }catch(e){
        if(live)setResult({data:null,error:e.message});
      }finally{
        if(live)timer=window.setTimeout(load,2500);
      }
    }
    load();
    return ()=>{live=false;window.clearTimeout(timer);};
  },[api,path,revision]);
  return result;
}
