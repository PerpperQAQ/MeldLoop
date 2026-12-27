import PMFixedReviews from "./PMFixedReviews";
import {useProjectSnapshot} from "./useProjectSnapshot";

export default function PMDelivery({project,api,refresh,focus,refreshKey}) {
  const {data,error}=useProjectSnapshot(api,"/projects/"+project.id+"/delivery",refreshKey);
  if(error)return <p role="alert">{error}</p>;
  if(!data)return <p role="status">正在核对成果权限…</p>;
  if(focus && !data.plans.some(v=>v.decision.id===focus.decision))return <p role="status">此成果不可查看，请重新选择。</p>;
  return <div className="ov-content">
    {!data.plans.length && <p className="ov-empty">当前没有可查看的成果决定。</p>}
    {data.plans.filter(v=>!focus || focus.decision===v.decision.id).map(v=><article className="pm-panel" key={v.decision.id}>
      <h2>{v.decision.instruction}</h2><p>决定 v{v.decision.revision}</p>
      <PMFixedReviews key={focus?.bundle || v.decision.id} initialBundle={focus?.bundle} decision={v.decision} api={api} revision={data.revision} canReview={data.can_review} refresh={refresh}/>
    </article>)}
  </div>;
}
