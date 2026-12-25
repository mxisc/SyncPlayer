<script setup lang="ts">
import {ref} from 'vue';

type Record={id:string;opened:string;playback_end:string;closed:string;duration:string};
const emit=defineEmits<{expand:[open:boolean]}>();
const api=()=>(window as unknown as {go:{main:{App:{PlaybackHistory():Promise<Record[]>;ResetPlaybackHistory():Promise<void>}}}}).go.main.App;
const rows=ref<Record[]>([]),dialog=ref<HTMLDialogElement>(),message=ref('');
const resetting=ref(false);
function interval(current:string,previous?:string){
 if(!current||!previous)return '—';
 const minutes=Math.floor((Date.parse(current.replace(' ','T'))-Date.parse(previous.replace(' ','T')))/60000);
 if(!Number.isFinite(minutes)||minutes<0)return '—';
 if(minutes===0)return '不足 1 分钟';
 const days=Math.floor(minutes/1440),hours=Math.floor(minutes/60)%24,rest=minutes%60;
 return [days?days+' 天':'',hours?hours+' 小时':'',rest?rest+' 分钟':''].filter(Boolean).join(' ');
}
async function readHistory(){
 try{rows.value=await api().PlaybackHistory();message.value=''}
 catch(e){message.value=String(e)}
}
function open(){dialog.value?.showModal();emit('expand',true);void readHistory()}
function close(){emit('expand',false)}
async function reset(){
 if(resetting.value)return;
 resetting.value=true;
 try{await api().ResetPlaybackHistory();rows.value=[];message.value=''}
 catch(e){message.value=String(e)}
 finally{resetting.value=false}
}
</script>

<template>
 <button class="history-link" @click="open" aria-haspopup="dialog" aria-label="查看播放记录" title="查看全部播放记录">
  <svg viewBox="0 0 16 16" width="14" height="14" fill="none" stroke="currentColor" stroke-width="1.3" aria-hidden="true"><circle cx="8" cy="8" r="6"/><path d="M8 4.5v4l2.5 1.4" stroke-linecap="round"/></svg>
  播放记录
 </button>
 <Teleport to="body">
  <dialog ref="dialog" class="play-history-dialog" aria-label="播放记录" @close="close">
   <p v-if="message" class="history-empty" role="status">{{message}}</p>
   <p v-else-if="!rows.length" class="history-empty">暂无历史记录</p>
   <div v-else class="history-table-wrap">
    <table><thead><tr><th>时间</th><th>时长</th><th>间隔</th></tr></thead>
     <tbody><tr v-for="(row,i) in rows" :key="row.id"><td>{{row.closed||'—'}}</td><td>{{row.duration}}</td><td>{{interval(row.closed,rows[i+1]?.closed)}}</td></tr></tbody>
    </table>
   </div>
   <footer class="history-actions"><button :disabled="resetting" @click="reset">重置</button><button autofocus @click="dialog?.close()">关闭</button></footer>
  </dialog>
 </Teleport>
</template>

<style scoped>
.app-shell .history-link{display:inline-flex;align-items:center;gap:5px;padding:4px 7px;font-size:11px;line-height:1.4;white-space:nowrap}
.play-history-dialog{width:fit-content;min-width:min(360px,calc(100vw - 36px));max-width:calc(100vw - 36px);max-height:75vh;box-sizing:border-box;background:#262a32;color:#e4e8ee;border:1px solid #404650;border-radius:8px;padding:16px;font-size:13px}
.play-history-dialog::backdrop{background:#080b12b8}
.history-actions{display:flex;justify-content:flex-end;gap:8px;align-items:center;padding-top:12px}
.history-actions button{padding:5px 12px;font-size:12px}
.history-empty{margin:0;padding:24px 16px;text-align:center;color:#aeb7c5}
.history-table-wrap{overflow:auto;max-height:52vh;border:1px solid #404650;border-radius:6px}
.play-history-dialog table{width:100%;border-collapse:collapse;font-variant-numeric:tabular-nums}
.play-history-dialog th,.play-history-dialog td{padding:9px 12px;text-align:center;white-space:nowrap;border-bottom:1px solid #404650}
.play-history-dialog :is(th,td):first-child{padding-inline-start:16px}
.play-history-dialog :is(th,td):last-child{padding-inline-end:16px}
.play-history-dialog th{position:sticky;top:0;background:#2e333c;color:#b9c2d0;font-size:12px;font-weight:600}
.play-history-dialog tbody tr:last-child td{border-bottom:0}
</style>
