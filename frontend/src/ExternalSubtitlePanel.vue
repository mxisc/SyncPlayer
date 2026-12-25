<script setup lang="ts">
import {ref,watch,onMounted,onBeforeUnmount} from 'vue';
import {displayExternalCues,type SubtitleCue} from './subtitleDisplay';

export type SubtitlePosition='top-left'|'top-center'|'top-right'|'middle-left'|'center'|'middle-right'|'bottom-left'|'bottom-center'|'bottom-right';
const POSITIONS:{id:SubtitlePosition;label:string}[]=[
 {id:'top-left',label:'左上'},{id:'top-center',label:'顶中'},{id:'top-right',label:'右上'},
 {id:'middle-left',label:'左中'},{id:'center',label:'中央'},{id:'middle-right',label:'右中'},
 {id:'bottom-left',label:'左下'},{id:'bottom-center',label:'底中'},{id:'bottom-right',label:'右下'},
];

const props=defineProps<{time:number;source:string;audioOnly:boolean;cacheVersion:number}>();
const emit=defineEmits<{caption:[text:{original:string;translation:string}];position:[pos:SubtitlePosition]}>();

type ExternalState={loaded:boolean;name:string;running:boolean;message:string;translated:boolean;cues:SubtitleCue[]};
type API={
 OpenSubtitle:()=>Promise<ExternalState|null>;
 ClearExternalSubtitle:()=>Promise<ExternalState>;
 ExternalSubtitleState:()=>Promise<ExternalState>;
 TranslateExternalSubtitle:(key:string)=>Promise<void>;
 StopExternalTranslation:()=>Promise<void>;
 PlaybackExternalSubtitle:(original:string,translation:string,position:string)=>Promise<void>;
};

const bridge=()=>(window as unknown as {go?:{main?:{App?:API}}}).go?.main?.App;
const api=()=>bridge()!;

const loaded=ref(false),name=ref(''),visible=ref(true),translate=ref(false),translating=ref(false),bilingual=ref(false),busy=ref(false),message=ref('');
const position=ref<SubtitlePosition>('bottom-center');
try{
 const saved=(localStorage.getItem('externalSubtitlePosition')||localStorage.getItem('subtitlePosition')) as SubtitlePosition|null;
 if(saved&&POSITIONS.some(p=>p.id===saved))position.value=saved;
}catch{}

let cues:SubtitleCue[]=[],generation=0,timer:number|undefined,reading=false,lastOverlayKey='';

function selectPosition(pos:SubtitlePosition){
 position.value=pos;
 try{localStorage.setItem('externalSubtitlePosition',pos);}catch{}
 emit('position',pos);
 syncDisplay(true);
}

function activeText(){
 if(!loaded.value||!visible.value)return {original:'',translation:''};
 const active=cues.filter(c=>c.start_ms<=props.time&&props.time<c.end_ms);
 if(!active.length)return {original:'',translation:''};
 if(!translate.value){
  return {original:'',translation:active.map(c=>c.original).filter(Boolean).join('\n')};
 }
 if(bilingual.value){
  return {
   original:active.map(c=>c.original).filter(Boolean).join('\n'),
   translation:active.map(c=>c.translation).filter(Boolean).join('\n'),
  };
 }
 return {original:'',translation:active.map(c=>c.translation||c.original).filter(Boolean).join('\n')};
}

function syncDisplay(force=false){
 const next=activeText();
 emit('caption',next);
 if(props.audioOnly){
  if(lastOverlayKey){lastOverlayKey='';bridge()?.PlaybackExternalSubtitle('','',position.value).catch(()=>{});}
  return;
 }
 const key=next.original+'\0'+next.translation+'\0'+position.value;
 if(!force&&key===lastOverlayKey)return;
 lastOverlayKey=key;
 bridge()?.PlaybackExternalSubtitle(next.original,next.translation,position.value).catch(error=>message.value=String(error));
}

function applyExternalState(state:ExternalState){
 loaded.value=!!state.loaded;
 name.value=state.name||'';
 translating.value=!!state.running;
 cues=displayExternalCues(state.cues||[]);
 message.value=state.message||'';
 if(!state.loaded){
  translate.value=false;
  translating.value=false;
 }else if(!state.running&&!state.translated){
  translate.value=false;
 }
 syncDisplay(true);
}

async function openFile(){
 if(!props.source||busy.value)return;
 const turn=++generation;busy.value=true;
 try{
  const state=await api().OpenSubtitle();
  if(turn!==generation||!state)return;
  visible.value=true;
  translate.value=false;
  applyExternalState(state);
 }catch(error){if(turn===generation)message.value=String(error);}
 finally{if(turn===generation)busy.value=false;}
}

async function clearFile(){
 if(busy.value)return;
 const turn=++generation;busy.value=true;
 try{
  const state=await api().ClearExternalSubtitle();
  if(turn!==generation)return;
  visible.value=true;
  translate.value=false;
  applyExternalState(state);
 }catch(error){if(turn===generation)message.value=String(error);}
 finally{if(turn===generation)busy.value=false;}
}

async function changeTranslate(){
 const turn=++generation;busy.value=true;
 try{
  if(translate.value){
   const alreadyDone=cues.length>0&&cues.every(c=>!!c.translation);
   if(alreadyDone){message.value='外挂字幕已翻译';syncDisplay(true);return;}
   await api().TranslateExternalSubtitle('');
   if(turn!==generation)return;
   translating.value=true;
   message.value='正在翻译外挂字幕';
   await readState();
  }else{
   if(translating.value){
    translating.value=false;
    await api().StopExternalTranslation().catch(()=>{});
    if(turn!==generation)return;
    message.value='已停止翻译';
   }
   syncDisplay(true);
  }
 }catch(error){
  if(turn===generation){
   translate.value=false;
   translating.value=false;
   message.value=String(error);
   syncDisplay(true);
  }
 }finally{if(turn===generation)busy.value=false;}
}

async function readState(){
 if(!loaded.value||!translating.value||reading)return;
 reading=true;const turn=generation;
 try{
  const state=await api().ExternalSubtitleState();
  if(turn!==generation)return;
  applyExternalState(state);
 }catch(error){if(turn===generation)message.value=String(error);}
 finally{reading=false;}
}

async function refreshFromBackend(){
 const turn=++generation;
 busy.value=false;
 const app=bridge();
 if(!app||!props.source){
  loaded.value=false;name.value='';visible.value=true;translate.value=false;translating.value=false;cues=[];message.value='';
  syncDisplay(true);
  return;
 }
 try{
  const state=await app.ExternalSubtitleState();
  if(turn!==generation)return;
  visible.value=true;
  if(!state.loaded||!state.translated)translate.value=false;
  applyExternalState(state);
 }catch{}
}

watch([visible,bilingual,()=>props.time,()=>props.audioOnly],()=>syncDisplay());
watch(()=>[props.source,props.cacheVersion],()=>{void refreshFromBackend();});
onMounted(()=>{
 emit('position',position.value);
 void refreshFromBackend();
 timer=window.setInterval(readState,500);
});
onBeforeUnmount(()=>{
 generation++;
 window.clearInterval(timer);
 bridge()?.PlaybackExternalSubtitle('','',position.value).catch(()=>{});
 bridge()?.StopExternalTranslation().catch(()=>{});
 emit('caption',{original:'',translation:''});
});
</script>

<template>
  <section class="side-section">
    <div class="section-heading"><h2>外挂字幕</h2><button v-if="loaded" class="subtle-btn" :disabled="busy" @click="clearFile">清除</button></div>
    <button v-if="!loaded" class="external-pick" :disabled="!source||busy" @click="openFile">选择 SRT</button>
    <template v-else>
      <div class="external-srt-row">
        <span class="external-srt-name" :title="name">{{name}}</span>
        <button class="subtle-btn" :disabled="!source||busy" @click="openFile">更换</button>
      </div>
      <div class="channel-switches">
        <label>显示字幕<input type="checkbox" role="switch" v-model="visible"></label>
        <label>翻译字幕<input type="checkbox" role="switch" v-model="translate" :disabled="busy" @change="changeTranslate"></label>
        <label v-if="translate">双语字幕<input type="checkbox" role="switch" v-model="bilingual"></label>
      </div>
      <label class="inline-field"><span>显示位置</span><select :value="position" aria-label="外挂字幕显示位置" @change="selectPosition(($event.target as HTMLSelectElement).value as SubtitlePosition)"><option v-for="pos in POSITIONS" :key="pos.id" :value="pos.id">{{pos.label}}</option></select></label>
    </template>
    <div v-if="message" class="subtitle-status" role="status">{{message}}</div>
  </section>
</template>

<style scoped>
.external-pick{width:100%;font-size:12px;padding:8px}
.external-srt-row{display:flex;align-items:center;gap:8px}
.external-srt-name{flex:1;min-width:0;font-size:11px;color:var(--dream-muted,#999);overflow:hidden;white-space:nowrap;text-overflow:ellipsis}
</style>
