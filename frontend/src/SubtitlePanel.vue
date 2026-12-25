<script setup lang="ts">
import {ref,computed,watch,onMounted,onBeforeUnmount,nextTick} from 'vue';
import {displaySubtitleCues,type SubtitleCue} from './subtitleDisplay';
const props=defineProps<{time:number;source:string;audioOnly:boolean;vrMode?:boolean;selectedId?:string}>();
const emit=defineEmits<{caption:[text:{original:string;translation:string}];picker:[open:boolean];'cache-reset':[]}>();
type Cue=SubtitleCue;
type State={running:boolean;message:string;processed_ms:number;progress?:number;cues:Cue[]};
type VRTarget={name:string;selected:boolean;has_srt:boolean;has_translated_srt:boolean};
type ExternalState={loaded:boolean;name:string;running:boolean;message:string;progress?:number;translated:boolean;cues:Cue[]};
type RuntimeStatus={model_installed:boolean;cuda_installed:boolean;downloading?:string;progress:number;downloaded_mb:number;total_mb:number;stage?:string;message?:string;error?:string};
type Provider={id:string;name:string;base_url:string};
type Profile={provider:string;base_url:string;model:string;json_mode:boolean;has_key:boolean;model_selected:boolean};
type Settings={selected:string;providers:Provider[];profiles:Profile[]};
type API={
 FetchAIModels:(provider:string)=>Promise<string[]>;
 AISettings:()=>Promise<Settings>;
 SaveAIProfile:(profile:Profile,key:string)=>Promise<Settings>;
 DeleteAIKey:(provider:string)=>Promise<Settings>;
 PlaybackSubtitle:(text:string)=>Promise<void>;
 StartSubtitles:(key:string,language:string,time:number,lowSpeech:boolean)=>Promise<void>;
 StopSubtitles:()=>Promise<void>;
 ResetSubtitleCache:()=>Promise<void>;
 SubtitleState:(time:number)=>Promise<State>;
 VRSubtitleTarget:()=>Promise<VRTarget>;
 GenerateVRSubtitles:(key:string,language:string,lowSpeech:boolean,bilingual:boolean)=>Promise<void>;
 TranslateVRSRT:(key:string,bilingual:boolean)=>Promise<boolean>;
 ExportCurrentSubtitles:(bilingual:boolean)=>Promise<string>;
 ExternalSubtitleState:()=>Promise<ExternalState>;
 StopExternalTranslation:()=>Promise<void>;
 SubtitleRuntimeStatus:()=>Promise<RuntimeStatus>;
 DownloadSubtitleRuntime:(component:string)=>Promise<void>;
 CancelSubtitleRuntimeDownload:()=>Promise<void>;
};
const bridge=()=>(window as unknown as {go?:{main?:{App?:API}}}).go?.main?.App;
const api=()=>bridge()!;
const savedKey=ref(false),lowSpeech=true,configReady=ref(false),showSettings=ref(false);
const providers=ref<Provider[]>([]),profiles=ref<Profile[]>([]),provider=ref('deepseek'),baseURL=ref(''),model=ref('');
const chosenProvider=computed(()=>providers.value.find(p=>p.id===provider.value));
function chooseProvider(){const p=profiles.value.find(p=>p.provider===provider.value);baseURL.value=p?.base_url||chosenProvider.value?.base_url||'';model.value=p?.model_selected?p.model:'';savedKey.value=!!p?.has_key;key.value='';message.value=''}
function applySettings(settings:Settings){providers.value=settings.providers;profiles.value=settings.profiles;provider.value=settings.selected;chooseProvider();configReady.value=true}
function draft():Profile{return {provider:provider.value,base_url:baseURL.value,model:model.value,json_mode:false,has_key:false,model_selected:!!model.value}}
async function persist(){const settings=await api().SaveAIProfile(draft(),key.value.trim());applySettings(settings)}
const enabled=ref(false),bilingual=ref(false),key=ref(''),language=ref(''),busy=ref(false),message=ref(''),processed=ref(0),hasCues=ref(false);
const vrTarget=ref<VRTarget>({name:'',selected:false,has_srt:false,has_translated_srt:false});
const vrGenerating=ref(false),vrTranslating=ref(false),vrProgress=ref(0);
const runtimeReady=ref(false);
const runtimeStatus=ref<RuntimeStatus>({model_installed:true,cuda_installed:false,progress:0,downloaded_mb:0,total_mb:0});
let runtimeTimer:number|undefined;
async function refreshRuntimeStatus(){
 if(!bridge())return;
 try{
  const st=await api().SubtitleRuntimeStatus();
  runtimeStatus.value=st;
  runtimeReady.value=true;
  if(st.downloading&&runtimeTimer===undefined){
   runtimeTimer=window.setInterval(()=>{void refreshRuntimeStatus()},500);
  }else if(!st.downloading&&runtimeTimer!==undefined){
   window.clearInterval(runtimeTimer);runtimeTimer=undefined;
  }
 }catch{}
}
async function downloadRuntime(component:'model'|'cuda'){
 if(!bridge()||runtimeStatus.value.downloading)return;
 try{
  await api().DownloadSubtitleRuntime(component);
  await refreshRuntimeStatus();
 }catch(error){message.value=String(error)}
}
async function cancelRuntimeDownload(){
 if(!bridge())return;
 try{await api().CancelSubtitleRuntimeDownload();await refreshRuntimeStatus();}catch{}
}
const jobActive=computed(()=>enabled.value||vrGenerating.value||vrTranslating.value);
const modelDialog=ref<HTMLDialogElement|null>(null),modelLoading=ref(false),models=ref<string[]>([]),modelQuery=ref(''),modelError=ref(''),modelLimit=ref(100);let modelRequest=0;
const filteredModels=computed(()=>models.value.filter(id=>id.toLocaleLowerCase().includes(modelQuery.value.trim().toLocaleLowerCase())));
watch(modelQuery,()=>modelLimit.value=100);
function closeModels(){const wasOpen=!!modelDialog.value?.open;modelRequest++;modelLoading.value=false;if(wasOpen){modelDialog.value?.close();emit('picker',false)}}
async function fetchModels(){
 if(jobActive.value||modelLoading.value||busy.value||!configReady.value)return;
 if(!key.value.trim()&&!savedKey.value){message.value='填写 API Key 后获取模型';return}
 if(!baseURL.value.trim()){message.value='请填写 API 地址';return}
 const request=++modelRequest;modelLoading.value=true;models.value=[];modelQuery.value='';modelError.value='';
 try{
  if(!modelDialog.value?.open){emit('picker',true);await nextTick();if(!modelDialog.value?.open)modelDialog.value?.showModal()}
  await persist();if(request!==modelRequest)return;
  const list=await api().FetchAIModels(provider.value);if(request!==modelRequest)return;
  models.value=list;message.value='请选择模型';
 }catch(error){if(request===modelRequest){modelError.value=String(error);message.value=String(error)}}
 finally{if(request===modelRequest)modelLoading.value=false}
}
async function providerChanged(){chooseProvider();model.value='';await fetchModels()}
async function selectModel(id:string){if(busy.value||modelLoading.value)return;busy.value=true;const request=modelRequest;try{model.value=id;await persist();if(request!==modelRequest)return;closeModels();showSettings.value=false;message.value='模型已选择'}catch(error){model.value='';modelError.value=String(error)}finally{busy.value=false}}
let timer:number,reading=false,generation=0,signature='',cues:Cue[]=[];
function updateCaption(){if(props.vrMode)return;const active=enabled.value?cues.filter(c=>c.start_ms<=props.time&&props.time<c.end_ms):[];emit('caption',{original:bilingual.value?active.map(c=>c.original).join('\n'):'',translation:active.map(c=>c.translation).join('\n')})}
function clearTrack(){signature='';hasCues.value=false;emit('caption',{original:'',translation:''});bridge()?.PlaybackSubtitle('').catch(()=>{})}
function srtTime(ms:number){const n=Math.max(0,Math.round(ms));return String(Math.floor(n/3600000)).padStart(2,'0')+':'+String(Math.floor(n/60000)%60).padStart(2,'0')+':'+String(Math.floor(n/1000)%60).padStart(2,'0')+','+String(n%1000).padStart(3,'0')}
function refreshTrack(force=false){
 if(props.vrMode)return;
 updateCaption();
 if(props.audioOnly)return;
 const text=enabled.value?cues.map((c,i)=>String(i+1)+'\n'+srtTime(c.start_ms)+' --> '+srtTime(c.end_ms)+'\n'+(bilingual.value&&c.original?c.original+'\n':'')+c.translation+'\n').join('\n'):'';
 if(!force&&signature===text)return;
 signature=text;
 api().PlaybackSubtitle(text).catch(error=>message.value=String(error));
}
async function refreshVRTarget(){
 if(!props.vrMode||!bridge())return;
 try{vrTarget.value=await api().VRSubtitleTarget()}catch{}
}
async function toggleVRGenerate(){
 const turn=++generation;busy.value=true;
 try{
  if(vrGenerating.value){
   await api().StopSubtitles();
   if(turn!==generation)return;
   vrGenerating.value=false;vrProgress.value=0;message.value='已停止';
  }else{
   if(!key.value.trim()&&!savedKey.value)throw new Error('请填写当前服务商的 API Key');
   await persist();
   await api().GenerateVRSubtitles('',language.value,lowSpeech,bilingual.value);
   if(turn!==generation)return;
   savedKey.value=true;key.value='';vrGenerating.value=true;vrProgress.value=0;processed.value=0;message.value='正在提取音频（0%）';
   await readState();
  }
 }catch(error){if(turn===generation){vrGenerating.value=false;message.value=String(error);}}
 finally{if(turn===generation)busy.value=false;}
}
async function toggleVRTranslateSRT(){
 const turn=++generation;busy.value=true;
 try{
  if(vrTranslating.value){
   await api().StopExternalTranslation();
   if(turn!==generation)return;
   vrTranslating.value=false;vrProgress.value=0;message.value='已停止翻译';
  }else{
   if(!key.value.trim()&&!savedKey.value)throw new Error('请填写当前服务商的 API Key');
   await persist();
   const started=await api().TranslateVRSRT('',bilingual.value);
   if(turn!==generation)return;
   savedKey.value=true;key.value='';
   if(started){vrTranslating.value=true;vrProgress.value=0;await readState();}
  }
 }catch(error){if(turn===generation){vrTranslating.value=false;message.value=String(error);}}
 finally{if(turn===generation)busy.value=false;}
}
async function exportLocalSRT(){
 if(busy.value||!hasCues.value)return;
 busy.value=true;
 try{const file=await api().ExportCurrentSubtitles(bilingual.value);message.value='已导出 '+file}
 catch(error){message.value=String(error)}
 finally{busy.value=false}
}
async function changeEnabled(){
  const turn=++generation;busy.value=true;
  try{
    if(enabled.value){if(!key.value.trim()&&!savedKey.value)throw new Error('请填写当前服务商的 API Key');await persist();await api().StartSubtitles('',language.value,Math.max(0,props.time),lowSpeech);if(turn!==generation)return;savedKey.value=true;key.value='';message.value='正在加载语音模型';await readState();}
    else{await api().StopSubtitles();message.value='已停止';}
  }catch(error){if(turn===generation){enabled.value=false;message.value=String(error);}}
  finally{if(turn===generation){busy.value=false;refreshTrack();}}
}
async function resetSubtitleCache(){
 if(busy.value)return;
 const turn=++generation;busy.value=true;
 try{
  await api().ResetSubtitleCache();
  if(turn!==generation)return;
  enabled.value=false;vrGenerating.value=false;vrTranslating.value=false;vrProgress.value=0;cues=[];processed.value=0;clearTrack();message.value='所有字幕缓存已重置';
  emit('cache-reset');
 }catch(error){if(turn===generation)message.value=String(error)}
 finally{if(turn===generation)busy.value=false}
}
async function saveKey(){await fetchModels()}
async function deleteKey(){busy.value=true;try{const selected=provider.value;const settings=await api().DeleteAIKey(selected);profiles.value=settings.profiles;chooseProvider();message.value='Key 已删除'}catch(error){message.value=String(error)}finally{busy.value=false}}
async function readState(){
  if(reading)return;
  if(props.vrMode){
   if(!vrGenerating.value&&!vrTranslating.value)return;
   reading=true;const turn=generation;
   try{
    if(vrGenerating.value){
     const state=await api().SubtitleState(0);
     if(turn!==generation)return;
     processed.value=state.processed_ms;vrProgress.value=state.progress??0;message.value=state.message;
     if(!state.running){vrGenerating.value=false;void refreshVRTarget();}
    }else if(vrTranslating.value){
     const state=await api().ExternalSubtitleState();
     if(turn!==generation)return;
     vrProgress.value=state.progress??0;message.value=state.message;
     if(!state.running){vrTranslating.value=false;void refreshVRTarget();}
    }
   }catch(error){if(turn===generation)message.value=String(error);}
   finally{reading=false;}
   return;
  }
  if(!enabled.value)return;
  reading=true;const turn=generation;
  try{const state=await api().SubtitleState(Math.max(0,props.time));if(turn!==generation)return;cues=displaySubtitleCues(state.cues||[]);hasCues.value=cues.length>0;processed.value=state.processed_ms;message.value=state.message;refreshTrack();}
  catch(error){if(turn===generation)message.value=String(error);}
  finally{reading=false;}
}
function formatTime(ms:number){const seconds=Math.floor(ms/1000);return Math.floor(seconds/60)+':'+String(seconds%60).padStart(2,'0');}
watch(bilingual,()=>refreshTrack(true));
watch(()=>props.time,updateCaption);
watch(enabled,updateCaption);

watch(()=>props.source,()=>{if(props.vrMode){void refreshVRTarget();return;}generation++;enabled.value=false;busy.value=false;cues=[];processed.value=0;message.value='';clearTrack();bridge()?.StopSubtitles().catch(()=>{});});
watch(()=>props.selectedId,()=>{if(props.vrMode)void refreshVRTarget();});
watch(()=>props.vrMode,vr=>{generation++;enabled.value=false;vrGenerating.value=false;vrTranslating.value=false;vrProgress.value=0;busy.value=false;cues=[];processed.value=0;message.value='';clearTrack();if(vr)void refreshVRTarget();});
onMounted(()=>{const app=bridge();if(!app)return;app.AISettings().then(async settings=>{applySettings(settings);if(!savedKey.value||!model.value)showSettings.value=true;if(!model.value&&savedKey.value)await fetchModels()}).catch(error=>message.value=String(error));void refreshRuntimeStatus();if(props.vrMode)void refreshVRTarget();timer=window.setInterval(readState,500);});
onBeforeUnmount(()=>{closeModels();generation++;window.clearInterval(timer);window.clearInterval(runtimeTimer);runtimeTimer=undefined;clearTrack();key.value='';bridge()?.StopSubtitles().catch(()=>{});bridge()?.StopExternalTranslation().catch(()=>{});});
</script>
<template>
  <section class="side-section">
    <div class="section-heading">
      <h2 class="subtitle-heading">字幕翻译<button class="current-model" :disabled="jobActive||busy||modelLoading||!configReady" :title="model||'选择模型'" @click="fetchModels">{{model||'选择模型'}}</button></h2>
      <div class="subtitle-head-actions">
        <span v-if="processed" class="auto-tag">{{formatTime(processed)}}</span>
        <button class="subtle-btn" :class="{active:showSettings}" :aria-expanded="showSettings" @click="showSettings=!showSettings">{{showSettings?'收起':'配置'}}</button>
      </div>
    </div>
    <div v-if="showSettings" class="subtitle-settings">
      <label class="field">AI 服务<select v-model="provider" :disabled="jobActive||busy||modelLoading||!configReady" @change="providerChanged"><option v-for="p in providers" :key="p.id" :value="p.id">{{p.name}}</option></select></label>
      <label v-if="provider==='custom'" class="field">API 地址<input v-model="baseURL" :disabled="jobActive||busy||modelLoading||!configReady" @change="model='';fetchModels()" placeholder="https://example.com/v1" spellcheck="false"></label>
      <label class="field">API Key<input v-model="key" type="password" :placeholder="savedKey?'已保存，留空使用现有 Key':'填写 API Key'" autocomplete="off" spellcheck="false" @change="fetchModels" :disabled="jobActive||busy||modelLoading"></label>
      <div class="key-actions"><button :disabled="jobActive||busy||!configReady||!baseURL.trim()||modelLoading||(!key.trim()&&!savedKey)" @click="saveKey">{{modelLoading?'获取中…':'获取模型'}}</button><button v-if="savedKey" :disabled="jobActive||busy" @click="deleteKey">删除密钥</button></div>
      <label class="inline-field"><span>原文语言</span><select v-model="language" :disabled="jobActive||busy"><option value="">自动识别</option><option value="ja">日语</option><option value="en">英语</option><option value="zh">中文</option></select></label>
      <div v-if="runtimeReady" class="runtime-box">
        <div class="runtime-row"><span>语音模型</span><span v-if="runtimeStatus.model_installed" class="auto-tag">已安装</span><button v-else class="subtle-btn" :disabled="!!runtimeStatus.downloading" @click="downloadRuntime('model')">下载 (465 MB)</button></div>
        <div class="runtime-row"><span>CUDA 加速 (N卡)</span><span v-if="runtimeStatus.cuda_installed" class="auto-tag">已安装</span><button v-else class="subtle-btn" :disabled="!!runtimeStatus.downloading" @click="downloadRuntime('cuda')">下载 (640 MB)</button></div>
      </div>
      <button class="subtle-reset" :disabled="busy||modelLoading" title="清除所有媒体的字幕缓存" @click="resetSubtitleCache">重置字幕缓存</button>
    </div>
    <div v-if="runtimeReady&&!runtimeStatus.model_installed&&!runtimeStatus.downloading&&!showSettings" class="runtime-prompt">
      <span>本地字幕需先下载语音模型</span>
      <button class="subtle-btn" @click="downloadRuntime('model')">一键下载 (465 MB)</button>
    </div>
    <div v-if="runtimeStatus.downloading" class="runtime-progress-wrap">
      <div class="runtime-row"><span class="runtime-msg">{{runtimeStatus.message||'正在下载…'}}</span><button class="subtle-btn" @click="cancelRuntimeDownload">取消</button></div>
      <div class="vr-progress" role="progressbar" :aria-valuenow="runtimeStatus.progress" aria-valuemin="0" aria-valuemax="100">
        <div class="vr-progress-track"><div class="vr-progress-fill" :style="{width:runtimeStatus.progress+'%'}"></div></div>
        <span class="vr-progress-pct">{{runtimeStatus.progress}}%</span>
      </div>
    </div>
    <div v-else-if="runtimeStatus.error" class="subtitle-status" role="status">{{runtimeStatus.message||runtimeStatus.error}}</div>
    <template v-if="vrMode">
      <div class="vr-target-row"><span class="vr-target-name" :title="vrTarget.name">{{vrTarget.name||'在媒体库中选择视频'}}</span><span v-if="vrTarget.has_translated_srt" class="auto-tag">已有 .zh.srt</span></div>
      <div class="channel-switches"><label>双语字幕<input type="checkbox" role="switch" v-model="bilingual" :disabled="jobActive||busy"></label></div>
      <div class="key-actions"><button :disabled="!vrGenerating&&(!vrTarget.selected||vrTranslating||busy||modelLoading||!configReady||!model)" @click="toggleVRGenerate">{{vrGenerating?'停止生成':'生成 .zh.srt'}}</button><button v-if="vrTarget.has_srt||vrTranslating" :disabled="!vrTranslating&&(!vrTarget.selected||vrGenerating||busy||modelLoading||!configReady||!model)" @click="toggleVRTranslateSRT">{{vrTranslating?'停止翻译':'翻译已有 SRT'}}</button></div>
      <div v-if="vrGenerating||vrTranslating" class="vr-progress" role="progressbar" :aria-valuenow="vrProgress" aria-valuemin="0" aria-valuemax="100">
        <div class="vr-progress-track"><div class="vr-progress-fill" :style="{width:vrProgress+'%'}"></div></div>
        <span class="vr-progress-pct">{{vrProgress}}%</span>
      </div>
    </template>
    <template v-else>
      <div class="channel-switches"><label>中文字幕<input type="checkbox" role="switch" v-model="enabled" :disabled="!source||busy||modelLoading||!configReady||!model" @change="changeEnabled"></label><label>双语字幕<input type="checkbox" role="switch" v-model="bilingual"></label></div>
      <button v-if="hasCues" :disabled="busy||modelLoading" @click="exportLocalSRT">导出 .zh.srt</button>
    </template>
    <div v-if="message" class="subtitle-status" role="status">{{message}}</div>
  </section>
  <Teleport to="body"><dialog ref="modelDialog" class="model-dialog" @cancel.prevent="closeModels">
   <header><h2>选择模型</h2><button :disabled="busy" @click="closeModels" aria-label="关闭">✕</button></header>
   <input v-model="modelQuery" class="model-search" placeholder="搜索模型" aria-label="搜索模型" :disabled="modelLoading">
   <div v-if="modelLoading" class="model-empty">正在获取模型…</div>
   <div v-else-if="modelError" class="model-empty model-error">{{modelError}}<button @click="fetchModels">重新获取</button></div>
   <div v-else class="model-results"><button v-for="id in filteredModels.slice(0,modelLimit)" :key="id" :disabled="busy" @click="selectModel(id)" :title="id">{{id}}<span>›</span></button><button v-if="filteredModels.length>modelLimit" @click="modelLimit+=100">显示更多</button><div v-if="!filteredModels.length" class="model-empty">没有匹配的模型</div></div>
  </dialog></Teleport>
</template>
<style>
.subtitle-heading{display:flex;align-items:baseline;gap:8px;min-width:0}.current-model{font-size:10px!important;color:#8fa1bc;background:transparent;border:0;border-radius:3px;padding:0!important;max-width:130px;overflow:hidden;white-space:nowrap;text-overflow:ellipsis;font-weight:400}.current-model:hover{color:#becaff;background:transparent}.model-dialog{width:min(600px,calc(100vw - 48px));max-height:75dvh;padding:20px;background:#131b29;color:#dce5f4;border:1px solid #35415a;border-radius:15px;box-shadow:0 24px 100px #0009}.model-dialog::backdrop{background:#050810b8}.model-dialog header{display:flex;align-items:center;justify-content:space-between;gap:12px;margin-bottom:16px}.model-dialog h2{font-size:17px;margin:0}.model-dialog header button{padding:6px 10px;background:transparent;border:0}.model-search{width:100%;margin-bottom:12px}.model-results{max-height:50dvh;overflow:auto;scrollbar-width:thin;scrollbar-color:#35415a transparent;display:flex;flex-direction:column;gap:5px}.model-results>button{display:flex;align-items:center;justify-content:space-between;gap:12px;text-align:left;font-size:13px;overflow-wrap:anywhere;padding:12px;background:#1a2435;border-color:#29364b}.model-results>button:hover{background:#263451;border-color:#6374a1}.model-results>button span{color:#8c9fc1}.model-empty{padding:28px 12px;text-align:center;color:#a3b2cb;display:flex;align-items:center;flex-direction:column;gap:16px}.model-error{color:#e9b297}
.subtitle-status{font-size:13px;line-height:1.6;color:#a9b8d1;overflow-wrap:anywhere}.video-stage video::cue{color:#fff;background:rgba(0,0,0,.72);font-size:20px;font-family:Segoe UI,Microsoft YaHei,sans-serif}</style>

<style>.subtitle-head-actions{display:flex;align-items:center;gap:6px;flex-shrink:0}.subtitle-settings{display:flex;flex-direction:column;gap:10px;padding:10px;border-radius:6px;background:var(--dream-inset,#111620);border:1px solid var(--dream-border,#2c3548)}.subtle-reset{font-size:12px;padding:7px 10px}.key-actions{display:flex;gap:8px}.key-actions button{flex:1;font-size:12px;padding:8px}.vr-target-row{display:flex;align-items:center;gap:8px}.vr-target-name{flex:1;min-width:0;font-size:12px;color:#b8c4d5;white-space:nowrap;overflow:hidden;text-overflow:ellipsis}.vr-target-row button{flex-shrink:0;font-size:12px;padding:6px 10px}.vr-progress{display:flex;align-items:center;gap:8px}.vr-progress-track{flex:1;height:6px;border-radius:999px;background:#111620;border:1px solid #2c3548;overflow:hidden}.vr-progress-fill{height:100%;background:#7887ef;transition:width .25s ease}.vr-progress-pct{font-size:11px;color:#9eb0cc;font-variant-numeric:tabular-nums;min-width:34px;text-align:right}.runtime-box{display:flex;flex-direction:column;gap:6px;padding-top:4px;border-top:1px solid var(--dream-border,#262e3c)}.runtime-row{display:flex;align-items:center;justify-content:space-between;gap:8px;font-size:12px;color:#b8c4d5}.runtime-prompt,.runtime-progress-wrap{display:flex;flex-direction:column;gap:6px;padding:8px 10px;border-radius:6px;background:var(--dream-inset,#111620);border:1px solid var(--dream-border,#2c3548);font-size:12px;color:#b8c4d5}.runtime-prompt{flex-direction:row;align-items:center;justify-content:space-between}.runtime-msg{flex:1;min-width:0;overflow:hidden;text-overflow:ellipsis;white-space:nowrap}</style>
