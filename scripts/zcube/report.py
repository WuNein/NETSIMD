"""Render an offline viewer from a sandbox.py output directory."""
import json,sys
from pathlib import Path

def render(folder):
    def load(k):return json.loads((folder/(k+'.json')).read_text())
    data={'metrics':load('report'),'designs':{n:load(n) for n in ['zcube','candidate']}}
    html="""<!doctype html><html lang="zh"><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>ZCube · 拓扑实验</title>
<style>
*{box-sizing:border-box}body{margin:auto;max-width:1080px;padding:4vw;font:16px/1.6 system-ui;background:#f4f6fa;color:#10293c}
h1{margin:.2em 0}header,button,small{font-weight:600;color:#12675d}
section{border:1px solid #d6e2e9;background:white;border-radius:14px;padding:20px;margin-top:18px;overflow:auto}
button{border:1px solid #d0dae5;border-radius:8px;padding:9px 16px;background:white;cursor:pointer;margin-right:6px}
button.active{background:#12675d;color:white}table{width:100%;text-align:right;font-variant-numeric:tabular-nums;border-collapse:collapse;white-space:nowrap}
td,th{padding:10px 8px;border-bottom:1px solid #edf1f8}th:first-child,td:first-child{text-align:left}
th{color:#597487;font-size:14px}tr.chosen{background:#e7f6f3}.grid{display:grid;grid-template-columns:repeat(auto-fit,minmax(300px,1fr));gap:24px}
.cell{display:inline-block;margin:3px;border-radius:5px;background:#156690;color:white;padding:3px 8px}.d{background:#9a4c24}
.map td{text-align:center;background:#f2f6f9;border:3px solid white;padding:4px}p{color:#486070}h3{margin-top:2px}#delta{font-weight:bold}
</style>
<header>NETSIMD　/　AI 网络实验　·　流级模型</header><h1>ZCube 接线对照</h1>
<p id="meta"></p>
<button id="test" onclick="draw('test')">留出流量</button><button id="train" onclick="draw('train')">训练流量</button>
<section><div id="delta"></div><table><thead><tr><th>接线</th><th>成本 ms ↓</th><th>P99 ms ↓</th><th>有效 Gbit/s ↑</th><th>交换机</th><th>交换机间链路</th></tr></thead><tbody id="rows"></tbody></table>
<p>成本为 P99、平均流完成时间和平均批次耗时的加权和。带宽为全网聚合值。不同架构的设备数量和链路预算不同。</p></section>
<section><h3>端点接在哪两台交换机上？</h3>
<p>行对应 A 组，列对应 B 组。每个格子表示这两台交换机共同连接的端点。蓝色为 Prefill，棕色为 Decode。编号从 0 开始。</p>
<div class="grid" id="maps"></div></section>
<section><h3>交换机间链路的峰值负载</h3><div class="grid" id="hot"></div></section>
<p>同一批合成请求在各架构上重放。未模拟 GPU 计算、PFC 或真实交换芯片队列。P99 表示网络流完成时间。</p>
<script>
const {metrics:m,designs:ds}=DATA;
const names={zcube:'ZCube 参考',candidate:'搜索候选',clos:'Clos 简化',roft:'ROFT 简化'};
const el=id=>document.getElementById(id);
el('meta').textContent=ds.zcube.a.length+' 个双口端点　·　每方向 '+m.gbps+' Gbit/s　·　种子 '+m.seed+'　·　'+m.steps+' 次提案　·　路由 '+m.policy;
function draw(mode){
 const d=m[mode]; for(let id of ['test','train'])el(id).classList.toggle('active',id===mode);
 const pct=x=>(Math.round((d.candidate[x]/d.zcube[x]-1)*10000)/100).toFixed(2)+'%';
 el('delta').textContent='候选相对参考　成本 '+pct('cost_ms')+'　P99 '+pct('p99_ms')+'　有效吞吐 '+pct('goodput_gbps');
 el('rows').innerHTML=Object.entries(d).map(([k,r])=>'<tr class="'+(k==='candidate'?'chosen':'')+'"><td>'+names[k]+'</td>'+[r.cost_ms.toFixed(2),r.p99_ms.toFixed(2),r.goodput_gbps.toFixed(2),r.switches,r.fabric_links].map(x=>'<td>'+x+'</td>').join('')+'</tr>').join('');
 el('hot').innerHTML=Object.keys(ds).map(k=>'<div><b>'+names[k]+'</b>'+Object.entries(d[k].hot_fabric_MiB).map(([edge,v])=>'<br>'+edge.replace('>',' → ')+'　'+v+' MiB').join('')+'</div>').join('');
}
for(const [k,d] of Object.entries(ds)){
 const ids=Array.from({length:d.a.length/d.k},(_,i)=>i);
 let t='<div><b>'+names[k]+'</b><table class="map"><tr><th></th>'+ids.map(i=>'<th>B'+i+'</th>').join('')+'</tr>';
 for(const i of ids)t+='<tr><th>A'+i+'</th>'+ids.map(j=>'<td>'+d.a.map((a,h)=>a===i&&d.b[h]===j?'<span class="cell '+(h>=d.a.length/2?'d':'')+'">'+h+'</span>':'').join('')+'</td>').join('')+'</tr>';
 el('maps').innerHTML+=t+'</table></div>';
}
draw('test')
</script></html>"""
    (folder/'index.html').write_text(html.replace('=DATA;', '='+json.dumps(data).replace('<','\\u003c')+';'))
if __name__=='__main__':render(Path(sys.argv[1]))
