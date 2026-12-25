<script setup lang="ts">
import {ref,computed,watch,onMounted,onBeforeUnmount,nextTick} from 'vue';
import Waveform from './Waveform.vue';
import SubtitlePanel from './SubtitlePanel.vue';
import ExternalSubtitlePanel,{type SubtitlePosition} from './ExternalSubtitlePanel.vue';
import VideoLibrary from './VideoLibrary.vue';
import PlaybackHistory from './PlaybackHistory.vue';
import {nextMedia,type PlaybackOrder} from './playlist';
import DeoHTTPSSetup from './DeoHTTPSSetup.vue';
import {deviceLabel} from './deviceLabel';
import {cyclePlan,cycleLevel,cycleMS,levelAt,peakTimes,frequencyAt,type Action} from './timeline';
type DiscoveredDevice={name:string;address:string;identity:string;signal:number};
type NativeState={fullscreen:boolean;time:number;duration:number;paused:boolean;seeking:boolean;buffering:boolean;loaded:boolean;ended?:boolean;message:string;connected?:boolean;name?:string;source?:string;rate?:number;sync_enabled?:boolean};
type VideoSelection={kind:string;name:string;url:string;item_id?:string;script:{name:string;points:Action[]}|null;warning:string};
type API={ConsumeLaunchMedia:()=>Promise<VideoSelection|null>;SetSyncSource:(source:SyncSource)=>Promise<void>;AudioSyncEnvelope:()=>Promise<Action[]>;FinishPlaybackOutput:()=>Promise<void>;SavedHandyKey:()=>Promise<string>;SetDeviceMode:(mode:string)=>Promise<void>;ConnectHandy:(key:string)=>Promise<void>;SetDeoConnectionMode:(mode:string)=>Promise<void>;CopyDeoMediaAddress:()=>Promise<void>;DeoMediaAddress:()=>Promise<string>;SelectVRSubtitleLibraryVideo:(id:string)=>Promise<unknown>;PlaybackCursorHidden:(hidden:boolean)=>Promise<void>;PlaybackSeekToast:(forward:boolean)=>Promise<void>;PlaybackPointerState:()=>Promise<{x:number;y:number;inside:boolean;relative_x?:number;relative_y?:number;video:boolean;native_focus:boolean;left:boolean;space:boolean;escape:boolean;fullscreen_key:boolean;arrow_left:boolean;arrow_right:boolean}>;FollowDeoMedia:(source:string)=>Promise<VideoSelection>;SetLibraryExpanded:(expanded:boolean)=>Promise<void>;OpenLibraryVideo:(id:string)=>Promise<VideoSelection>;SetPlaybackMode:(mode:string)=>Promise<void>;ConnectDeo:(host:string)=>Promise<void>;DisconnectDeo:()=>Promise<void>;TickDeo:(offset:number,stroke:boolean,vibration:boolean)=>Promise<void>;PlaybackLayout:(x:number,y:number,w:number,h:number,viewport:number,overlay:number)=>Promise<void>;PlaybackState:()=>Promise<NativeState>;PlaybackPause:(pause:boolean)=>Promise<void>;PlaybackSeek:(seconds:number)=>Promise<void>;PlaybackVolume:(volume:number)=>Promise<void>;PlaybackFullscreen:(full:boolean)=>Promise<void>;DiscoverDevices:()=>Promise<DiscoveredDevice[]>;ConnectDevice:(name:string,identity:string)=>Promise<void>;ReportPlayback:(event:string,snapshot:Record<string,unknown>)=>Promise<void>;Connect:(a:string)=>Promise<void>;Disconnect:()=>Promise<void>;DeviceState:()=>Promise<{connected:boolean;message:string;kind:string}>;Stop:()=>Promise<void>;Tick:(t:number,s:boolean,v:boolean)=>Promise<void>;OpenVideo:()=>Promise<VideoSelection|null>;OpenScript:()=>Promise<{name:string;actions:number;duration:number;points:Action[]}|null>};
type SyncSource='script'|'audio';
const bridge=()=> (window as unknown as {go?:{main?:{App?:API}}}).go?.main?.App;
const wailsRuntime=()=> (window as unknown as {runtime?:{EventsOn?:(event:string,cb:(...args:unknown[])=>void)=>()=>void}}).runtime;
const api=()=>bridge()!;
const waveformDemo=import.meta.env.DEV&&!bridge()&&new URLSearchParams(location.search).has('waveform-demo');
const demoEnvelope=waveformDemo?[
  0,0,0,8,12,18,25,32,42,53,65,78,90,100,82,64,38,18,0,0,
  25,84,28,86,25,91,32,96,31,84,27,73,22,60,16,8,0,0,
].map((pos,index)=>({at:index*20,pos})):[];
const syncSource=ref<SyncSource>(waveformDemo?'audio':'script');
const syncSourceBusy=ref(false),audioBusy=ref(false),audioError=ref('');
const audioPoints=ref<Action[]>([]);
let audioRequest=0;

function resetAudioEnvelope(){
  audioRequest++;
  audioPoints.value=[];
  audioBusy.value=false;
  audioError.value='';
}

async function refreshAudioEnvelope(){
  resetAudioEnvelope();
  if(syncSource.value!=='audio'||!source.value||!bridge())return;
  const request=audioRequest;
  audioBusy.value=true;
  try{
    const envelope=await api().AudioSyncEnvelope();
    if(request!==audioRequest)return;
    audioPoints.value=envelope;
    if(playing.value&&connected.value)play();
  }catch(e){
    if(request===audioRequest)audioError.value=String(e);
  }finally{
    if(request===audioRequest)audioBusy.value=false;
  }
}

async function changeSyncSource(next:SyncSource){
  if(next===syncSource.value||syncSourceBusy.value)return;
  stopMCPMotion(true);
  armed.value=false;
  syncSourceBusy.value=true;
  try{
    if(bridge())await api().SetSyncSource(next);
    syncSource.value=next;
    void refreshAudioEnvelope();
    if(playing.value&&connected.value)play();
  }catch(e){status.value=String(e)}
  finally{syncSourceBusy.value=false}
}
const devices=ref<DiscoveredDevice[]>([]),selectedIdentity=ref(''),connected=ref(false),busy=ref(false),status=ref('请先连接设备'),strokeEnabled=ref(true),vibrationEnabled=ref(false),offset=ref(0),videoName=ref(''),scriptName=ref(''),stage=ref<HTMLElement>(),source=ref(''),armed=ref(false);try{const saved=JSON.parse(localStorage.getItem('selectedDevice')||'null');if(typeof saved?.name==='string'&&typeof saved.identity==='string'){devices.value=[{name:saved.name,identity:saved.identity,address:'',signal:0}];selectedIdentity.value=saved.identity}}catch{}
const deviceMode=ref('bluetooth'),handyKey=ref(''),deviceKind=ref('bluetooth');
const isHandy=computed(()=>deviceMode.value==='internet'||deviceKind.value==='handy-bluetooth');
async function changeDeviceMode(){busy.value=true;try{await pauseVideo();await api().SetDeviceMode(deviceMode.value);connected.value=false;deviceKind.value='bluetooth';vibrationEnabled.value=false;status.value='请选择并连接设备'}catch(e){const state=await api().DeviceState().catch(()=>null);if(state)deviceMode.value=state.kind==='handy-internet'?'internet':'bluetooth';status.value=String(e)}finally{busy.value=false}}
async function connectInternet(){busy.value=true;try{await api().ConnectHandy(handyKey.value);connected.value=true;deviceKind.value='handy-internet';vibrationEnabled.value=false;status.value='Handy 已连接';await readPlayback();if(playing.value)play()}catch(e){connected.value=false;status.value=String(e)}finally{busy.value=false}}
const deoMediaAddress=ref(''),copiedAddress=ref(false);
let copyAddressTimer:number|undefined;
async function copyAddress(){try{await api().CopyDeoMediaAddress();copiedAddress.value=true;window.clearTimeout(copyAddressTimer);copyAddressTimer=window.setTimeout(()=>{copiedAddress.value=false},1500)}catch(e){status.value=String(e)}}
const audioCaption=ref({original:'',translation:''});const externalCaption=ref({original:'',translation:''});const externalPosition=ref<SubtitlePosition>('bottom-center');const subtitleCacheVersion=ref(0);const mediaKind=ref('video');const mediaBusy=ref(false),librarySelected=ref('');const modeBusy=ref(false);const playbackMode=ref('mpv'),deoConnectionMode=ref('remote'),deoConnected=ref(false),deoSync=ref(false),deoBusy=ref(false),deoMessage=ref('');
const safeOffset=()=>Number.isFinite(Number(offset.value))?Math.trunc(Number(offset.value)):0;
const activeOverlays=new Set<string>();
function setOverlay(source:string,open:boolean){if(open)activeOverlays.add(source);else activeOverlays.delete(source);bridge()?.SetLibraryExpanded(activeOverlays.size>0)}
let playbackGeneration=0,fullscreenLayoutTimer:number|undefined,fullscreenBusy=false;
async function changePlaybackMode(next:'mpv'|'deovr'=playbackMode.value as 'mpv'|'deovr'){if(next===playbackMode.value||modeBusy.value)return;stopMCPMotion(true);modeBusy.value=true;try{if(next==='deovr'&&deoConnectionMode.value==='remote'&&!await checkDeoHTTPS('playback'))return;await pauseVideo();await stop();await api().SetPlaybackMode(next);playbackGeneration++;deoSync.value=false;deoConnected.value=false;source.value='';videoName.value='';scriptName.value='';points.value=[];mediaKind.value='video';currentMs.value=0;durationMs.value=0;playbackMode.value=next;deoMediaAddress.value=await api().DeoMediaAddress();await layout()}catch(e){status.value=String(e)}finally{modeBusy.value=false}}
async function changeDeoConnectionMode(next:'local'|'remote'=deoConnectionMode.value as 'local'|'remote'){if(next===deoConnectionMode.value||deoBusy.value||modeBusy.value)return;deoBusy.value=true;try{if(next==='remote'&&!await checkDeoHTTPS('connection'))return;await api().SetDeoConnectionMode(next);deoConnectionMode.value=next;deoConnected.value=false;deoSync.value=false;deoMediaAddress.value=await api().DeoMediaAddress();await stop()}catch(e){status.value=String(e)}finally{deoBusy.value=false}}

const selectedDevice=computed(()=>devices.value.find(d=>d.identity===selectedIdentity.value));
let timer:number;let sending=false;
const points=ref<Action[]>([]),currentMs=ref(0),durationMs=ref(0),playing=ref(false);
type MCPMotion={kind:string;points:Action[];durationMs:number;running:boolean;startedAt:number};
const mcpMotion=ref<MCPMotion|null>(null),mcpTimeMs=ref(0);
let mcpRaf=0;
function stopMCPMotion(clear=false){
  if(mcpRaf){window.cancelAnimationFrame(mcpRaf);mcpRaf=0}
  if(clear){mcpMotion.value=null;mcpTimeMs.value=0}
  else if(mcpMotion.value?.running){mcpMotion.value={...mcpMotion.value,running:false}}
}
function stepMCPMotion(){
  mcpRaf=0;
  const m=mcpMotion.value;
  if(!m||!m.running)return;
  const elapsed=Math.max(0,Math.round(performance.now()-m.startedAt));
  if(elapsed>=m.durationMs){
    mcpTimeMs.value=m.durationMs;
    mcpMotion.value={...m,running:false};
    return;
  }
  mcpTimeMs.value=elapsed;
  mcpRaf=window.requestAnimationFrame(stepMCPMotion);
}
function startMCPMotion(kind:string,pts:Action[],durMs:number){
  stopMCPMotion(false);
  const total=Math.max(1,Math.round(durMs||pts.at(-1)?.at||0));
  mcpTimeMs.value=0;
  mcpMotion.value={kind,points:pts,durationMs:total,running:true,startedAt:performance.now()};
  mcpRaf=window.requestAnimationFrame(stepMCPMotion);
}
watch(playing,v=>{if(v)stopMCPMotion(true)});
let stateTimer:number,stateReading=false;
let logTimer:number;let nativeReading=false;let observer:ResizeObserver;const volume=ref(100),fullscreen=ref(false);const native=ref<NativeState>({fullscreen:false,time:0,duration:0,paused:true,seeking:false,buffering:false,loaded:false,message:''});
const controlsIdle=ref(false),controlsHovered=ref(false),playbackControls=ref<HTMLElement>();const controlsVisible=computed(()=>!fullscreen.value||!controlsIdle.value||controlsHovered.value||dragging.value||seekBusy.value);let hideControlsTimer:number|undefined;let pointerSample='',domPointerSample='';let inputTimer:number,inputReading=false;let nativeButtons={left:false,space:false,escape:false,fullscreen_key:false,arrow_left:false,arrow_right:false};
watch(source,resetAudioEnvelope,{flush:'sync'});
const waveformTitle=computed(()=>mcpMotion.value?(mcpMotion.value.running?'MCP 实时波形':'MCP 波形（已结束）'):undefined);
const waveformAudio=computed(()=>!mcpMotion.value&&syncSource.value==='audio');
const waveformPoints=computed(()=>mcpMotion.value?mcpMotion.value.points:(syncSource.value==='audio'?(waveformDemo?demoEnvelope:audioPoints.value):points.value));
const waveformTime=computed(()=>mcpMotion.value?mcpTimeMs.value:currentMs.value);
const waveformDuration=computed(()=>mcpMotion.value?mcpMotion.value.durationMs:durationMs.value);
const waveformOffset=computed(()=>mcpMotion.value?0:safeOffset());
const waveformCanSeek=computed(()=>!mcpMotion.value&&!!source.value&&durationMs.value>0&&!seekBusy.value);
const scriptPeaks=computed(()=>peakTimes(mcpMotion.value?mcpMotion.value.points:points.value));
const scriptFrequency=computed(()=>frequencyAt(scriptPeaks.value,mcpMotion.value?mcpTimeMs.value:Math.max(0,currentMs.value+safeOffset())));
function controlsDelay(y:number){return y<1/3||y>2/3?3000:1000}
function revealControls(delay=1000){controlsIdle.value=false;window.clearTimeout(hideControlsTimer);if(fullscreen.value)hideControlsTimer=window.setTimeout(()=>{controlsIdle.value=true},delay)}
function pointerMoved(event:PointerEvent){const sample=event.screenX+':'+event.screenY;if(sample===domPointerSample)return;domPointerSample=sample;const r=stage.value?.getBoundingClientRect();revealControls(r&&r.height>0?controlsDelay((event.clientY-r.top)/r.height):3000)}
function controlsEnter(){controlsHovered.value=true}
function controlsLeave(){controlsHovered.value=false}
async function readPointer(){if(inputReading)return;inputReading=true;try{const p=await api().PlaybackPointerState();const sample=`${p.x}:${p.y}`;if(fullscreen.value){const r=playbackControls.value?.getBoundingClientRect();const x=(p.relative_x??-1)*window.innerWidth,y=(p.relative_y??-1)*window.innerHeight;controlsHovered.value=!!(controlsVisible.value&&p.inside&&!p.video&&r&&x>=r.left&&x<r.right&&y>=r.top&&y<r.bottom)}if(p.inside&&sample!==pointerSample)revealControls(controlsDelay(p.relative_y??0.5));pointerSample=sample;const click=p.left&&!nativeButtons.left&&p.video;const space=p.space&&!nativeButtons.space&&p.native_focus;const escape=p.escape&&!nativeButtons.escape&&p.native_focus;const full=p.fullscreen_key&&!nativeButtons.fullscreen_key&&p.native_focus;const direction=p.native_focus&&p.arrow_left!==p.arrow_right?(p.arrow_right?1:-1):0;const now=performance.now();const first=direction!==nativeSeekDirection;if(first){nativeSeekDirection=direction;nativeSeekNext=now+350}const repeat=direction!==0&&!first&&now>=nativeSeekNext;nativeButtons=p;if(escape&&fullscreen.value){revealControls();void toggleFullscreen()}else if(full){revealControls();void toggleFullscreen()}else if(direction&&(first||repeat)){if(repeat)nativeSeekNext=now+180;void seekByKey(direction*5)}else if(click||space){revealControls();void togglePlayback()}}catch(e){logPlayback("input_error",String(e))}finally{inputReading=false}}
watch(fullscreen,()=>{pointerSample='';domPointerSample='';controlsHovered.value=false;revealControls()});
function logPlayback(event:string,message=''){api().ReportPlayback(event,{time_ms:currentMs.value,duration_ms:durationMs.value,paused:native.value.paused,seeking:native.value.seeking,armed:armed.value,connected:connected.value,has_script:!!scriptName.value,stroke_enabled:strokeEnabled.value,vibration_enabled:vibrationEnabled.value,output:output.value,offset:safeOffset(),message}).catch(()=>{})}
function jsLog(event:ErrorEvent){logPlayback('js_error',event.message)}
function promiseLog(event:PromiseRejectionEvent){logPlayback('js_error',String(event.reason))}
async function pauseVideo(){armed.value=false;playing.value=false;await stop();if(source.value)await api().PlaybackPause(true).catch(()=>{});armed.value=false;playing.value=false;await stop()}
async function layout(){if(playbackMode.value==='deovr')return;const r=stage.value?.getBoundingClientRect();if(r)await api().PlaybackLayout(r.x,r.y,r.width,r.height,window.innerWidth,fullscreen.value&&controlsVisible.value?(playbackControls.value?.getBoundingClientRect().height||0):0).catch(()=>{})}
async function readPlayback(){if(nativeReading||modeBusy.value||mediaBusy.value)return;nativeReading=true;const gen=playbackGeneration;const modeAtStart=playbackMode.value;try{const s=await api().PlaybackState();if(gen!==playbackGeneration||modeAtStart!==playbackMode.value||modeBusy.value||mediaBusy.value)return;native.value=s;if(fullscreen.value!==s.fullscreen){fullscreen.value=!!s.fullscreen;await nextTick();await layout()}if(playbackMode.value==='deovr'){deoConnected.value=!!s.connected;deoSync.value=!!s.sync_enabled;if(!s.sync_enabled)armed.value=false;deoMessage.value=s.message||'';const nextSource=s.source||'';if(nextSource!==source.value){armed.value=false;await stop();scriptName.value='';points.value=[];source.value=nextSource;if(nextSource){const media=await api().FollowDeoMedia(nextSource);if(gen!==playbackGeneration||playbackMode.value!=='deovr'||modeBusy.value||mediaBusy.value)return;if(media.item_id)librarySelected.value=media.item_id;scriptName.value=media.script?.name||'';points.value=media.script?.points||[];if(syncSource.value==='script')status.value=media.warning||(media.script?'已自动匹配脚本':'未找到同名脚本');void refreshAudioEnvelope();}}videoName.value=s.name||'';}if(!dragging.value&&!seekBusy.value)currentMs.value=Math.round(s.time*1000)||0;durationMs.value=Math.round(s.duration*1000)||0;const active=!dragging.value&&!seekBusy.value&&s.loaded&&!s.paused&&!s.seeking&&!s.buffering&&!s.ended;if(playing.value&&!active){armed.value=false;if(s.ended&&!dragging.value&&!seekBusy.value&&!s.seeking)await api().FinishPlaybackOutput();else await stop();}if(active&&(!playing.value||(playbackMode.value==='deovr'&&deoSync.value&&!armed.value)))play();playing.value=active;if(active)handledEnd=false;if(playbackMode.value==='mpv'&&s.ended&&!dragging.value&&!seekBusy.value&&!s.seeking&&!handledEnd){handledEnd=true;await advancePlaylist()}if(s.message)status.value=s.message;}catch(e){await stop();playing.value=false;status.value=String(e)}finally{nativeReading=false}}
const dragging=ref(false),seekBusy=ref(false);let resumeAfterSeek=false,dragPause:Promise<void>=Promise.resolve(),dragGeneration=0;
watch([fullscreen,controlsVisible,dragging,seekBusy],async()=>{await api().PlaybackCursorHidden(fullscreen.value&&!controlsVisible.value&&!dragging.value&&!seekBusy.value).catch(e=>logPlayback("cursor_error",String(e)));await nextTick();await layout()});
function beginScrub(){if(!source.value||dragging.value||seekBusy.value)return;dragging.value=true;dragGeneration++;resumeAfterSeek=!native.value.paused;armed.value=false;playing.value=false;dragPause=(async()=>{await stop();await api().PlaybackPause(true)})().catch(e=>{status.value=String(e);resumeAfterSeek=false});logPlayback('seeking','drag.begin')}
function previewScrub(seconds:number){if(!dragging.value)beginScrub();if(!dragging.value)return;currentMs.value=Math.max(0,Math.min(durationMs.value,Math.round(seconds*1000)))}
async function finishScrub(seconds:number){if(!dragging.value||seekBusy.value)return;const generation=dragGeneration;dragging.value=false;seekBusy.value=true;const target=Math.max(0,Math.min(durationMs.value/1000,seconds));currentMs.value=Math.round(target*1000);try{await dragPause;await api().PlaybackSeek(target);if(generation!==dragGeneration)return;if(resumeAfterSeek)await api().PlaybackPause(false);logPlayback('seeked','drag.commit')}catch(e){status.value=String(e)}finally{seekBusy.value=false}}
async function cancelScrub(){if(!dragging.value)return;dragging.value=false;seekBusy.value=true;try{await dragPause;if(resumeAfterSeek)await api().PlaybackPause(false)}catch(e){status.value=String(e)}finally{seekBusy.value=false}}
function formatTime(ms:number){const s=Math.floor(ms/1000);return Math.floor(s/60)+':'+String(s%60).padStart(2,'0')}
async function toggleFullscreen(){if(fullscreenBusy)return;fullscreenBusy=true;const full=!fullscreen.value;try{await api().PlaybackFullscreen(full);fullscreen.value=full;await nextTick();await layout();window.clearTimeout(fullscreenLayoutTimer);fullscreenLayoutTimer=window.setTimeout(layout,150)}catch(e){status.value=String(e)}finally{fullscreenBusy=false}}
function fullscreenKeys(e:KeyboardEvent){if(e.defaultPrevented||httpsSetup.value||document.querySelector('dialog[open]'))return;const target=e.target as HTMLElement|null;const editing=!!target?.closest('input,select,textarea,[contenteditable="true"]');const interactive=!!target?.closest('button,a,[role="button"],[role="radio"],[role="switch"]');if(!e.repeat&&e.key==='Escape'&&fullscreen.value){e.preventDefault();revealControls();void toggleFullscreen()}else if((!editing||target?.matches('input[aria-label="播放进度"]'))&&(e.key==='ArrowLeft'||e.key==='ArrowRight')&&!e.altKey&&!e.ctrlKey&&!e.metaKey){e.preventDefault();const now=performance.now();if(!e.repeat||now>=webSeekNext){webSeekNext=now+(e.repeat?180:350);void seekByKey(e.key==='ArrowRight'?5:-5)}}else if(!e.repeat&&!editing&&!interactive&&!e.ctrlKey&&!e.metaKey&&!e.altKey&&e.code==='Space'){e.preventDefault();revealControls();void togglePlayback()}else if(!e.repeat&&!editing&&!e.ctrlKey&&!e.metaKey&&!e.altKey&&e.key.toLowerCase()==='f'){e.preventDefault();revealControls();void toggleFullscreen()}}
function stageClicked(e:MouseEvent){if((e.target as HTMLElement)?.closest('button,input,select,a'))return;revealControls();void togglePlayback()}
watch([strokeEnabled,vibrationEnabled,offset],()=>logPlayback('parameters'));
async function readDeviceState(){if(busy.value||stateReading)return;stateReading=true;try{const s=await api().DeviceState();if(busy.value)return;deviceKind.value=s.kind||'bluetooth';deviceMode.value=s.kind==='handy-internet'?'internet':'bluetooth';if(!connected.value&&s.connected){connected.value=true;status.value=s.message||'设备已连接'}else if(connected.value&&!s.connected){connected.value=false;armed.value=false;await pauseVideo();status.value=s.message}}catch(e){status.value=String(e)}finally{stateReading=false}}
const plannedCycles=computed(()=>cyclePlan(points.value));
const output=computed(()=>connected.value&&armed.value&&playing.value&&
  (strokeEnabled.value||(syncSource.value==='audio'&&vibrationEnabled.value))?plannedOutput():0);
function plannedOutput(){const ms=Math.max(0,currentMs.value+safeOffset());
if(syncSource.value==='audio'){
  return isHandy.value?0:levelAt(audioPoints.value,ms);
}const cycles=plannedCycles.value;let lo=0,hi=cycles.length;while(lo<hi){const mid=(lo+hi)>>>1;if(cycles[mid].start<=ms)lo=mid+1;else hi=mid;}const c=cycles[lo-1];if(!c||ms>=c.end)return 0;const rate=playbackMode.value==='deovr'?Math.max(0.001,native.value.rate||1):1;const period=(c.end-c.start)/rate;const level=cycleLevel(period,10);if(period<cycleMS[10])return 10;return level>0&&(ms-c.start)/rate<cycleMS[level]?level:0;}
async function seekFromWave(seconds:number){if(!source.value||seekBusy.value)return;beginScrub();previewScrub(seconds);await finishScrub(seconds)}
async function stop(){armed.value=false;try{await api().Stop()}catch(e){status.value=String(e)}}
async function scanDevices(){if(busy.value||connected.value)return;busy.value=true;status.value='正在扫描设备…';try{const found=await api().DiscoverDevices();devices.value=found;if(!found.some(d=>d.identity===selectedIdentity.value))selectedIdentity.value=found[0]?.identity||'';status.value=found.length?'请选择设备连接':'未找到支持的设备'}catch(e){status.value=String(e)}finally{busy.value=false}}
async function connect(){const d=selectedDevice.value;if(!d){await scanDevices();return}busy.value=true;status.value='正在查找并连接设备…';try{await api().ConnectDevice(d.name,d.identity);deviceKind.value=(await api().DeviceState()).kind||'bluetooth';if(isHandy.value)vibrationEnabled.value=false;connected.value=true;try{localStorage.setItem('selectedDevice',JSON.stringify({name:d.name,identity:d.identity}))}catch{}status.value='设备已连接';await readPlayback();if(playing.value){play();logPlayback('sync.attached');}}catch(e){connected.value=false;status.value=String(e)}finally{busy.value=false}}
async function disconnect(){busy.value=true;connected.value=false;armed.value=false;stopMCPMotion(false);await pauseVideo();try{await api().Disconnect();status.value='设备已断开'}catch(e){status.value='设备已断开：'+String(e)}finally{busy.value=false}}
function acceptVideo(n:VideoSelection){stopMCPMotion(true);playbackGeneration++;handledEnd=false;mediaKind.value=n.kind||'video';videoName.value=n.name;source.value=n.url+Date.now();scriptName.value=n.script?.name||'';points.value=n.script?.points||[];currentMs.value=0;durationMs.value=0;status.value=(syncSource.value==='script'&&n.warning)||(n.script?'已加载媒体和同名脚本':'已加载媒体');if(playbackMode.value==='mpv')void refreshAudioEnvelope();}
async function openVideo(){if(mediaBusy.value)return;mediaBusy.value=true;try{dragGeneration++;resumeAfterSeek=false;await cancelScrub();await pauseVideo();await layout();const n=await api().OpenVideo();if(n){acceptVideo(n);librarySelected.value=''}}catch(e){scriptName.value='';points.value=[];status.value=String(e)}finally{mediaBusy.value=false}}
async function openLibraryVideo(id:string){if(mediaBusy.value||modeBusy.value)return;if(playbackMode.value==='deovr'&&!deoConnected.value){librarySelected.value=id;try{await api().SelectVRSubtitleLibraryVideo(id)}catch(e){status.value=String(e)}return false}mediaBusy.value=true;try{dragGeneration++;resumeAfterSeek=false;await cancelScrub();await pauseVideo();await layout();scriptName.value='';points.value=[];const n=await api().OpenLibraryVideo(id);acceptVideo(n);librarySelected.value=id;return true}catch(e){status.value=String(e);return false}finally{mediaBusy.value=false}}
async function openScript(){if(mediaBusy.value)return;mediaBusy.value=true;try{stopMCPMotion(true);await pauseVideo();await stop();const s=await api().OpenScript();if(s){scriptName.value=s.name;points.value=s.points;if(!cyclePlan(s.points).length)status.value='脚本没有完整往返，播放不会输出动作'}}catch(e){status.value=String(e)}finally{mediaBusy.value=false}}
async function tick(){if(sending||!connected.value||modeBusy.value||mediaBusy.value||syncSourceBusy.value)return;sending=true;try{if(armed.value&&playing.value){if(playbackMode.value==='deovr')await api().TickDeo(safeOffset(),strokeEnabled.value,vibrationEnabled.value);else await api().Tick(Math.max(0,currentMs.value+safeOffset()),strokeEnabled.value,vibrationEnabled.value)}}catch(e){await pauseVideo();armed.value=false;status.value=String(e)}finally{sending=false}}
function play(){armed.value=connected.value&&(syncSource.value==='audio'?audioPoints.value.length>1:!!scriptName.value)&&(playbackMode.value!=='deovr'||deoSync.value);if(!armed.value&&syncSource.value==='script')status.value='同步未就绪'}
let launchQueued=false,stopLaunchEvent:(()=>void)|undefined,stopMCPEvents:Array<()=>void>=[];
async function consumeLaunchMedia(){
 if(!bridge())return;
 if(mediaBusy.value||modeBusy.value){launchQueued=true;return}
 mediaBusy.value=true;
 try{
  await layout();
  const n=await api().ConsumeLaunchMedia();
  if(n){
   dragGeneration++;resumeAfterSeek=false;dragging.value=false;
   acceptVideo(n);librarySelected.value='';
   await layout();
   await api().PlaybackPause(false);
   native.value.paused=false;
   play();
  }
 }catch(e){status.value=String(e)}
 finally{
  mediaBusy.value=false;
  if(launchQueued){launchQueued=false;void consumeLaunchMedia()}
 }
}
onMounted(()=>{if(!bridge())return;const rt=wailsRuntime();stopLaunchEvent=rt?.EventsOn?.('launch:open-media',()=>{void consumeLaunchMedia()});const onMCPOpen=rt?.EventsOn?.('mcp:open-media',(payload:unknown)=>{const p=payload as {selection?:VideoSelection;autoplay?:boolean}|undefined;if(!p?.selection)return;dragGeneration++;resumeAfterSeek=false;dragging.value=false;acceptVideo(p.selection);if(p.selection.item_id)librarySelected.value=p.selection.item_id;if(p.autoplay){native.value.paused=false;play()}});const onMCPMode=rt?.EventsOn?.('mcp:playback-mode',async(mode:unknown)=>{const next=mode==='deovr'?'deovr':'mpv';if(next===playbackMode.value)return;playbackGeneration++;deoSync.value=false;deoConnected.value=false;source.value='';videoName.value='';scriptName.value='';points.value=[];mediaKind.value='video';currentMs.value=0;durationMs.value=0;playbackMode.value=next;deoMediaAddress.value=await api().DeoMediaAddress().catch(()=>'');await layout()});const onMCPSync=rt?.EventsOn?.('mcp:sync-source',(next:unknown)=>{if(next!=='script'&&next!=='audio')return;if(next===syncSource.value)return;stopMCPMotion(true);armed.value=false;syncSource.value=next;void refreshAudioEnvelope();if(playing.value&&connected.value)play()});const onMCPMotion=rt?.EventsOn?.('mcp:motion',(payload:unknown)=>{const p=payload as {kind?:string;points?:Action[];duration_ms?:number}|undefined;if(!p)return;if(p.kind==='stop'){stopMCPMotion(false);status.value='MCP 动作已停止';return}if(Array.isArray(p.points)&&p.points.length>=2){startMCPMotion(p.kind||'pattern',p.points,Number(p.duration_ms)||0);status.value=p.kind==='pattern'?'MCP 动作序列运行中':'MCP 指令运行中'}});stopMCPEvents=[onMCPOpen,onMCPMode,onMCPSync,onMCPMotion].filter((fn):fn is ()=>void=>!!fn);inputTimer=window.setInterval(readPointer,40);api().SavedHandyKey().then(key=>{if(!handyKey.value)handyKey.value=key}).catch(e=>{status.value=String(e)});timer=window.setInterval(async()=>{if(nativeReading||modeBusy.value||mediaBusy.value)return;await readPlayback();await tick()},100);stateTimer=window.setInterval(readDeviceState,500);logTimer=window.setInterval(()=>logPlayback('snapshot'),10000);window.addEventListener('error',jsLog);window.addEventListener('unhandledrejection',promiseLog);window.addEventListener('resize',layout);window.addEventListener('keydown',fullscreenKeys);observer=new ResizeObserver(layout);if(stage.value)observer.observe(stage.value);void layout().then(()=>void consumeLaunchMedia())});onBeforeUnmount(()=>{if(!bridge())return;stopMCPMotion(true);stopLaunchEvent?.();for(const off of stopMCPEvents)off();stopMCPEvents=[];window.clearInterval(inputTimer);window.clearInterval(timer);window.clearInterval(stateTimer);window.clearInterval(logTimer);window.clearTimeout(hideControlsTimer);window.clearTimeout(seekToastTimer);window.clearTimeout(fullscreenLayoutTimer);window.clearTimeout(copyAddressTimer);observer?.disconnect();window.removeEventListener('resize',layout);window.removeEventListener('keydown',fullscreenKeys);window.removeEventListener('error',jsLog);window.removeEventListener('unhandledrejection',promiseLog);stop()});
async function channelsChanged(){logPlayback("parameters");if(!connected.value)return;if(playing.value)play();if(armed.value&&playing.value){await tick()}else{await stop()}}
let playbackChanging=false;
async function togglePlayback(){if(!source.value||playbackChanging||dragging.value||seekBusy.value||mediaBusy.value||modeBusy.value)return;playbackChanging=true;try{const paused=!native.value.paused;await api().PlaybackPause(paused);native.value.paused=paused;if(!paused)play();else {playing.value=false;await stop()}}catch(e){status.value=String(e)}finally{playbackChanging=false}}
const httpsSetup=ref(false);let httpsPending='';
watch(httpsSetup,async open=>{setOverlay('https',open);if(open)await pauseVideo()});
async function checkDeoHTTPS(pending:string){try{const s=await (api() as any).DeoHTTPSStatus();if(s.ready)return true;httpsPending=pending;httpsSetup.value=true}catch(e){status.value=String(e)}return false}
async function httpsSaved(){httpsSetup.value=false;const pending=httpsPending;httpsPending='';if(pending==='playback')await changePlaybackMode('deovr');else if(pending==='connection')await changeDeoConnectionMode('remote');else if(playbackMode.value==='deovr'&&deoConnectionMode.value==='remote')await changeDeoConnectionMode('remote')}
function closeHTTPS(){httpsSetup.value=false;httpsPending=''}
const playlistIDs=ref<string[]>([]),playbackOrder=ref<PlaybackOrder>('sequence');let handledEnd=false;
try{const saved=localStorage.getItem('playbackOrder');if(['once','sequence','repeat-all','repeat-one','shuffle'].includes(saved||''))playbackOrder.value=saved as PlaybackOrder}catch{}
watch(playbackOrder,value=>{try{localStorage.setItem('playbackOrder',value)}catch{}});
async function advancePlaylist(){
 if(!source.value||mediaBusy.value||modeBusy.value)return;
 await api().FinishPlaybackOutput();
 if(playbackOrder.value==='repeat-one'){
  await api().PlaybackSeek(0);await api().PlaybackPause(false);return;
 }
 const id=nextMedia(playlistIDs.value,librarySelected.value,playbackOrder.value);
 if(!id)return;
 if(await openLibraryVideo(id))await api().PlaybackPause(false);
}
const playbackModes:PlaybackOrder[]=['sequence','repeat-all','repeat-one','shuffle','once'];
const playbackModeLabel=computed(()=>({'sequence':'顺序播放','repeat-all':'列表循环','repeat-one':'单曲循环','shuffle':'随机播放','once':'单次播放'}[playbackOrder.value]));
function cyclePlaybackOrder(){playbackOrder.value=playbackModes[(playbackModes.indexOf(playbackOrder.value)+1)%playbackModes.length]}
let nativeSeekDirection=0,nativeSeekNext=0,webSeekNext=0;
const seekToast=ref('');let seekToastTimer:number|undefined;
async function seekByKey(delta:number){
 if(!source.value||!native.value.loaded||!durationMs.value||seekBusy.value||dragging.value||mediaBusy.value||modeBusy.value||httpsSetup.value||document.querySelector('dialog[open]'))return;
 const target=Math.max(0,Math.min(durationMs.value,currentMs.value+delta*1000));
 if(target===currentMs.value)return;seekBusy.value=true;armed.value=false;playing.value=false;
 try{
  await api().PlaybackSeek(target/1000);currentMs.value=target;
  if(playbackMode.value==='mpv'&&mediaKind.value==='video'){
   await api().PlaybackSeekToast(delta>0);
  }else{
   seekToast.value=delta>0?'⏩︎':'⏪︎';
   window.clearTimeout(seekToastTimer);seekToastTimer=window.setTimeout(()=>{seekToast.value=''},850);
  }
 }catch(e){status.value=String(e)}finally{seekBusy.value=false}
}
</script>
<template>
<main class="app-shell" :class="{'playback-fullscreen':fullscreen,'controls-hidden':fullscreen&&!controlsVisible&&!dragging&&!seekBusy}" @pointermove="pointerMoved">

  
  <DeoHTTPSSetup v-if="httpsSetup" @close="closeHTTPS" @saved="httpsSaved"/>
  <div class="workspace">
    <aside class="library-panel">
      <VideoLibrary :audio-allowed="playbackMode==='mpv'" :busy="mediaBusy||modeBusy||seekBusy||dragging" :selected="librarySelected" @queue="playlistIDs=$event" @select="openLibraryVideo" @expand="setOverlay('library',$event)"/>
      <section class="side-section"><div class="section-heading"><h2>媒体</h2><span v-if="playbackMode==='mpv'" class="count">{{(source?1:0)+(scriptName?1:0)}} / 2</span></div><button v-if="playbackMode==='mpv'" class="file-card" :disabled="mediaBusy" @click="openVideo"><span class="file-icon">▷</span><span class="file-content"><span class="file-label">{{mediaKind==='audio'?'音声':'视频 / 音声'}}</span><span class="file-name" :title="videoName">{{videoName||'选择视频或音声'}}</span></span><span class="file-arrow">＋</span></button><button class="file-card" :disabled="mediaBusy" @click="openScript"><span class="file-icon script-icon">∿</span><span class="file-content"><span class="file-label">脚本</span><span class="file-name" :title="scriptName">{{scriptName||'选择脚本'}}</span></span><span class="file-arrow">＋</span></button></section>
    </aside>
    <div class="view-panel">
      <div class="player-surface"><section class="video-stage" ref="stage" @click="stageClicked"><div v-if="playbackMode==='deovr'" class="empty-state"><div class="play-symbol">VR</div><h2>VR 播放</h2><span>{{deoConnected?(native.loaded?'画面在头显中播放':'等待头显打开视频'):'等待连接'}}</span></div><div v-else-if="mediaKind==='audio'" class="empty-state audio-stage"><div class="play-symbol">♪</div><h2 :title="videoName">{{videoName}}</h2><div v-if="audioCaption.translation||audioCaption.original" class="audio-caption" aria-live="off"><div v-if="audioCaption.original" class="caption-original">{{audioCaption.original}}</div><div v-if="audioCaption.translation" class="caption-translation">{{audioCaption.translation}}</div></div><div v-if="externalCaption.translation||externalCaption.original" :class="['audio-caption','external-caption','pos-'+externalPosition]" aria-live="off"><div v-if="externalCaption.original" class="caption-original">{{externalCaption.original}}</div><div v-if="externalCaption.translation" class="caption-translation">{{externalCaption.translation}}</div></div></div><div v-else-if="!source" class="empty-state idle-stage"><button class="idle-open" :disabled="mediaBusy" @click="openVideo" aria-label="选择媒体"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5"><path d="M3 7a2 2 0 0 1 2-2h5l2 2h7a2 2 0 0 1 2 2v10H3Z"/><path d="m10 11 5 3-5 3Z"/></svg></button></div><div v-if="seekToast" class="seek-toast" role="status">{{seekToast}}</div></section>
      <div class="playback-controls" ref="playbackControls" @pointerenter="controlsEnter" @pointerleave="controlsLeave" @focusin="revealControls()"><button :disabled="!source" :aria-label="playing?'暂停':'播放'" @click="togglePlayback">{{playing?'Ⅱ':'▷'}}</button><button v-if="playbackMode==='mpv'" class="playback-order-button" :disabled="mediaBusy||modeBusy" :title="playbackModeLabel+' · 点击切换'" :aria-label="playbackModeLabel+'，点击切换播放顺序'" @click="cyclePlaybackOrder"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.7" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><template v-if="playbackOrder==='shuffle'"><path d="M3 6h3c4 0 8 12 12 12h3m-4-4 4 4-4 4M3 18h3c1.7 0 3.4-2.2 5-5m2-3c1.7-2.5 3.3-4 5-4h3m-4-4 4 4-4 4"/></template><template v-else-if="playbackOrder==='repeat-all'||playbackOrder==='repeat-one'"><path d="m17 2 4 4-4 4M3 11V9a3 3 0 0 1 3-3h15M7 22l-4-4 4-4m14-1v2a3 3 0 0 1-3 3H3"/><text v-if="playbackOrder==='repeat-one'" x="12" y="15" text-anchor="middle" fill="currentColor" stroke="none" font-size="10">1</text></template><template v-else-if="playbackOrder==='sequence'"><path d="M4 6h16M4 12h12M4 18h8m4-3 4 3-4 3"/></template><template v-else><path d="m6 4 12 8-12 8Z"/><path d="M21 5v14"/></template></svg></button><span>{{formatTime(currentMs)}} / {{formatTime(durationMs)}}</span><input type="range" min="0" :max="durationMs||1" :value="currentMs" :disabled="!source||seekBusy" @pointerdown="beginScrub" @input="previewScrub(Number(($event.target as HTMLInputElement).value)/1000)" @change="finishScrub(Number(($event.target as HTMLInputElement).value)/1000)" @pointerup="finishScrub(Number(($event.target as HTMLInputElement).value)/1000)" @pointercancel="cancelScrub" aria-label="播放进度"><span v-if="syncSource==='script'" class="progress-frequency" :title="scriptName?'脚本频率':'未加载脚本'">{{scriptFrequency.toFixed(2)}} <small>Hz</small></span><input v-if="playbackMode==='mpv'" class="volume" type="range" min="0" max="100" v-model.number="volume" :disabled="!source" aria-label="音量" @input="api().PlaybackVolume(volume)"><button v-if="playbackMode==='mpv'" @click="toggleFullscreen">{{fullscreen?'退出全屏':'全屏'}}</button></div>
      </div>
      <Waveform :title="waveformTitle" :points="waveformPoints" :demo="waveformDemo&&waveformAudio" :audio="waveformAudio" :show-level="!isHandy&&!mcpMotion" :empty-text="syncSource==='audio'?(audioBusy?'正在分析音轨…':audioError||'暂无音轨'):'暂无脚本'" :time="waveformTime" :duration="waveformDuration" :offset="waveformOffset" :output="output" :can-seek="waveformCanSeek" @seek="seekFromWave" @seek-start="beginScrub" @seek-preview="previewScrub" @seek-end="finishScrub" @seek-cancel="cancelScrub"/>
    </div>
    <aside class="sidebar">
      <section class="side-section"><div class="section-heading"><h2>播放模式</h2><PlaybackHistory @expand="setOverlay('history',$event)"/></div><div class="playback-mode-options" role="radiogroup" aria-label="播放模式"><label :class="{selected:playbackMode==='mpv'}"><input type="radio" name="playback-mode" value="mpv" :checked="playbackMode==='mpv'" :disabled="mediaBusy||modeBusy||deoBusy||seekBusy||dragging" @change="changePlaybackMode('mpv')"><span>本地播放</span></label><label :class="{selected:playbackMode==='deovr'}"><input type="radio" name="playback-mode" value="deovr" :checked="playbackMode==='deovr'" :disabled="mediaBusy||modeBusy||deoBusy||seekBusy||dragging" @change="changePlaybackMode('deovr')"><span>VR 播放</span></label></div><template v-if="playbackMode==='deovr'"><div class="playback-mode-options" role="radiogroup" aria-label="VR 连接位置"><label :class="{selected:deoConnectionMode==='local'}"><input type="radio" name="deo-location" value="local" :checked="deoConnectionMode==='local'" :disabled="deoBusy||modeBusy" @change="changeDeoConnectionMode('local')"><span>本地</span></label><label :class="{selected:deoConnectionMode==='remote'}"><input type="radio" name="deo-location" value="remote" :checked="deoConnectionMode==='remote'" :disabled="deoBusy||modeBusy" @change="changeDeoConnectionMode('remote')"><span>远程</span></label></div><div v-if="deoConnectionMode==='remote'" class="address-block"><div class="field-head"><span>媒体库地址</span><button class="subtle-btn" :disabled="deoBusy||modeBusy" @click="httpsPending='' ;httpsSetup=true">HTTPS 配置</button></div><div v-if="deoMediaAddress" class="address-row"><input readonly :value="deoMediaAddress" aria-label="媒体库地址" @focus="($event.target as HTMLInputElement).select()"><button class="copy-inline" @click="copyAddress">{{copiedAddress?'已复制':'复制'}}</button></div></div><div v-if="deoMessage" class="subtitle-status">{{deoMessage}}</div></template></section>


      <section class="side-section"><div class="section-heading"><h2>设备</h2><span class="device-dot" :class="{online:connected}"></span></div><div class="playback-mode-options" role="radiogroup" aria-label="设备连接方式"><label :class="{selected:deviceMode==='bluetooth'}"><input type="radio" name="device-mode" value="bluetooth" v-model="deviceMode" :disabled="busy" @change="changeDeviceMode">蓝牙</label><label :class="{selected:deviceMode==='internet'}"><input type="radio" name="device-mode" value="internet" v-model="deviceMode" :disabled="busy" @change="changeDeviceMode">互联网</label></div><template v-if="deviceMode==='internet'"><label class="field">Handy key<input type="password" autocomplete="off" v-model="handyKey" :disabled="connected||busy"></label><button :disabled="busy||(!connected&&!handyKey.trim())" @click="connected?disconnect():connectInternet()">{{busy?'处理中…':connected?'断开连接':'连接 Handy'}}</button></template><template v-else><select v-model="selectedIdentity" aria-label="选择设备" :disabled="connected||busy"><option value="" disabled>选择设备</option><option v-for="d in devices" :key="d.identity" :value="d.identity">{{deviceLabel(d)}}</option></select><div class="device-actions"><button class="connect-button" :disabled="connected||busy" @click="scanDevices">扫描设备</button><button class="connect-button" :disabled="busy||(!connected&&!selectedDevice)" @click="connected?disconnect():connect()">{{busy?'处理中…':connected?'断开连接':'连接设备'}}</button></div></template></section>
      <section class="side-section"><div class="section-heading"><h2>同步</h2></div>
        <div class="playback-mode-options" role="radiogroup" aria-label="同步来源">
          <label :class="{selected:syncSource==='script'}"><input type="radio" name="sync-source" :checked="syncSource==='script'" :disabled="syncSourceBusy||mediaBusy||modeBusy||deoBusy" @change="changeSyncSource('script')"><span>脚本</span></label>
          <label :class="{selected:syncSource==='audio'}"><input type="radio" name="sync-source" :checked="syncSource==='audio'" :disabled="syncSourceBusy||mediaBusy||modeBusy||deoBusy" @change="changeSyncSource('audio')"><span>音轨</span></label>
        </div>
        <div v-if="syncSource==='audio'&&(audioBusy||audioError)" class="subtitle-status" role="status">{{audioBusy?'正在分析音轨…':audioError}}</div>
        <div class="channel-switches motion-channels"><label>伸缩<input type="checkbox" v-model="strokeEnabled" @change="channelsChanged" role="switch"></label><label v-if="!isHandy">震动<input type="checkbox" v-model="vibrationEnabled" @change="channelsChanged" role="switch"></label></div><label class="inline-field"><span>时间偏移</span><span class="offset-input"><input type="number" v-model.number="offset" step="100"><small>ms</small></span></label></section>
      <SubtitlePanel :audio-only="mediaKind==='audio'" :vr-mode="playbackMode==='deovr'" :selected-id="librarySelected" @caption="audioCaption=$event" @picker="setOverlay('models',$event)" @cache-reset="subtitleCacheVersion++" :time="currentMs" :source="source"/>
      <ExternalSubtitlePanel :audio-only="mediaKind==='audio'" :cache-version="subtitleCacheVersion" @caption="externalCaption=$event" @position="externalPosition=$event" v-if="playbackMode==='mpv'" :time="currentMs" :source="source"/>

      <div class="session-status" role="status"><span class="status-dot"></span><span>{{status}}</span></div>
    </aside>
  </div>
</main>
</template>
<style>




.player-surface{display:flex;flex-direction:column;flex:1;min-height:0;border:1px solid #262e3c;border-radius:14px;overflow:hidden;background:#131822}
.seek-toast{position:absolute;top:50%;left:50%;transform:translate(-50%,-50%);z-index:5;pointer-events:none;background:#10141daa;color:#fff;border:1px solid #ffffff40;border-radius:6px;padding:12px 20px;font-size:16px;white-space:nowrap}.player-surface .video-stage{border:0;border-radius:0;background:#0b1019}
.player-surface .playback-controls{flex-shrink:0;margin:0;padding:12px 14px;background:#131822;border-top:1px solid #262e3c}
.player-surface .empty-state{background:radial-gradient(ellipse at center,#182031 0,#0b1019 75%)}
.idle-open{width:76px;height:76px;display:grid;place-items:center;padding:18px;border-radius:20px;background:#1a2232;border-color:#303b50;color:#93a2cd}.idle-open svg{width:38px;height:38px}
.sidebar{scrollbar-width:thin;scrollbar-color:#35415a transparent}

.audio-stage h2{max-width:80%;overflow:hidden;text-overflow:ellipsis;white-space:nowrap}.audio-stage .play-symbol{width:96px;height:96px;font-size:60px;border-radius:28px}

:root{font-family:Inter,Segoe UI,Microsoft YaHei,sans-serif;color:#e6e9f0;background:#0b0e14;font-synthesis:none;color-scheme:dark}*{box-sizing:border-box}body{margin:0}button,input,select{font:inherit}button{border:1px solid #303646;background:#202633;color:#e6e9f0;border-radius:9px;padding:10px 14px;cursor:pointer;transition:background .15s,border-color .15s}button:hover{background:#2b3343;border-color:#515b70}button:disabled{opacity:.4;cursor:default}button:focus-visible,input:focus-visible,select:focus-visible{outline:2px solid #7d8cff;outline-offset:3px}input,select{min-width:0;border:1px solid #303646;background:#111620;color:#e6e9f0;border-radius:8px;padding:10px 12px;outline:none}input:disabled{opacity:.6}.app-shell{height:100dvh;min-height:560px;display:flex;flex-direction:column;padding:0 22px 20px}.topbar{height:72px;flex-shrink:0;display:flex;align-items:center;justify-content:space-between;gap:20px}.brand,.top-actions{display:flex;align-items:center;gap:12px}.brand-mark{display:grid;place-items:center;width:31px;height:31px;border-radius:9px;background:#7786f5;color:#111528;font-size:21px;font-weight:800}h1{font-size:19px;letter-spacing:-.5px;font-weight:650;margin:0}.top-actions{gap:18px}.connection-status{display:flex;align-items:center;gap:7px;font-size:13px;color:#7f8a9d}.connection-status i,.device-dot{width:7px;height:7px;border-radius:50%;background:#596174}.connection-status.online{color:#71d5b2}.online i,.device-dot.online{background:#71d5b2}.danger{background:#2d1d24;border-color:#55313e;color:#f29ba8;font-size:13px}.danger:hover{background:#44232e}.workspace{display:grid;grid-template-columns:minmax(0,1fr) 282px;gap:18px;flex:1;min-height:0}.view-panel{display:flex;flex-direction:column;gap:14px;min-width:0;min-height:0}.video-stage{position:relative;flex:1;min-height:170px;border:1px solid #242b37;border-radius:14px;overflow:hidden;background:#040609}.video-stage video{position:absolute;inset:0;width:100%;height:100%;object-fit:contain}.empty-state{position:absolute;inset:0;display:flex;flex-direction:column;align-items:center;justify-content:center;gap:16px;background:radial-gradient(ellipse at center,#171e31 0,#080b12 72%)}.play-symbol{width:68px;height:68px;border:1px solid #37415b;background:#1c2436;border-radius:20px;display:grid;place-items:center;color:#9faafd;font-size:40px}.empty-state h2{font-size:20px;font-weight:500;margin:0;color:#b8c1d5}.primary{background:#7887ef;color:#101426;border-color:#8997ff;font-weight:650}.primary:hover{background:#919fff;border-color:#aab4ff}.sidebar{background:#131822;border:1px solid #262e3c;border-radius:14px;padding:20px;display:flex;flex-direction:column;gap:24px;min-width:0;overflow-y:auto}.side-section{display:flex;flex-direction:column;gap:12px}.section-heading{display:flex;align-items:center;justify-content:space-between}.section-heading h2{font-size:14px;margin:0;font-weight:600;color:#dce2f0}.count{font-size:12px;color:#6e7a91;font-variant-numeric:tabular-nums}.file-card{display:flex;align-items:center;text-align:left;gap:10px;padding:12px 10px;background:#1a202d;border-color:#2b3445;width:100%}.file-icon{flex-shrink:0;font-size:23px;color:#9ca9ff;background:#262e49;border-radius:8px;width:34px;height:38px;display:grid;place-items:center}.script-icon{color:#7fdbcb;background:#1a3736}.file-content{min-width:0;display:flex;flex-direction:column;gap:5px;flex:1}.file-label{font-size:12px;color:#8c99af}.file-name{font-size:13px;white-space:nowrap;overflow:hidden;text-overflow:ellipsis;display:block}.file-arrow{font-size:20px;color:#6d7a92}.play-button,.connect-button{width:100%;font-size:13px}.device-name{font-size:15px;color:#c2cce0}.field{display:flex;flex-direction:column;gap:8px;font-size:12px;color:#8896ad}.field input{width:100%;font-size:13px}.auto-tag{background:#233732;color:#7bd4b7;padding:3px 8px;border-radius:5px;font-size:11px}.session-status{margin-top:auto;border-top:1px solid #283142;padding-top:16px;display:flex;gap:9px;align-items:flex-start;font-size:12px;line-height:1.6;color:#9aa9c1;overflow-wrap:anywhere}.status-dot{width:5px;height:5px;background:#8094b8;border-radius:50%;margin-top:7px;flex-shrink:0}.view-panel>.waveform{flex-shrink:0;margin:0}
@media(min-width:1600px){.app-shell{padding:0 30px 26px}.workspace{grid-template-columns:minmax(0,1fr) 310px;gap:22px}.sidebar{padding:24px}.topbar{height:80px}}
@media(max-width:1000px){.app-shell{padding:0 14px 14px}.workspace{grid-template-columns:minmax(0,1fr) 240px;gap:12px}.sidebar{padding:15px;gap:20px}.topbar{height:64px}}
@media(max-width:720px){.app-shell{height:auto;min-height:100dvh}.workspace{grid-template-columns:1fr}.video-stage{min-height:300px}.sidebar{overflow:visible}.top-actions{gap:9px}.connection-status{font-size:11px}}

.app-shell{padding-top:20px}.sidebar-brand{display:flex;align-items:center;justify-content:space-between;gap:10px;padding-bottom:18px;border-bottom:1px solid #293142}.sidebar-brand .brand{gap:9px}.sidebar-brand .brand-mark{width:27px;height:27px;font-size:18px;border-radius:8px}.sidebar-brand h1{font-size:16px;font-weight:600;letter-spacing:-.3px}.sidebar-brand .connection-status{padding:5px}.audio-caption{position:absolute;bottom:clamp(24px,6%,60px);left:50%;transform:translateX(-50%);width:max-content;max-width:min(88%,900px);max-height:38%;overflow:auto;text-align:center;white-space:pre-line;background:linear-gradient(135deg,#1b2433ed,#101722ed);border:1px solid #7c91b126;border-radius:16px;padding:18px 28px;box-shadow:0 12px 40px #0004;backdrop-filter:blur(16px);pointer-events:none}.caption-original{font-size:clamp(14px,1.1vw,18px);line-height:1.65;color:#a8b7cd;margin-bottom:8px}.caption-translation{font-size:clamp(20px,1.65vw,28px);font-weight:500;line-height:1.65;color:#f1f4fa;letter-spacing:.3px;text-wrap:pretty}.caption-original:last-child{margin-bottom:0}@media(min-width:1600px){.app-shell{padding-top:26px}}@media(max-width:1000px){.app-shell{padding-top:14px}}@media(max-width:720px){.audio-caption{padding:12px 18px;border-radius:12px}}

.app-shell.playback-fullscreen{padding:0;min-height:0;height:100dvh;background:#000}.playback-fullscreen .workspace{display:flex;gap:0}.playback-fullscreen .view-panel{flex:1;gap:0}.playback-fullscreen .sidebar,.playback-fullscreen .waveform{display:none}.playback-fullscreen .player-surface{border:0;border-radius:0}.playback-fullscreen .video-stage{border:0;border-radius:0;min-height:0}.playback-fullscreen .playback-controls{display:flex;min-height:64px;padding:14px 24px;background:#10141ceF;border-top:1px solid #ffffff12;gap:16px}.playback-fullscreen.controls-hidden .playback-controls{display:none}.progress-frequency{color:#82e1d1;min-width:70px;text-align:right;font-variant-numeric:tabular-nums}.progress-frequency small{font-size:11px;color:#94abae}.playback-controls input[aria-label="播放进度"]{accent-color:#82e1d1;cursor:pointer}.playback-fullscreen .playback-controls button{background:#202734;border-color:#354051}

.channel-switches.motion-channels{flex-direction:row;gap:8px}.motion-channels label{flex:1;min-width:0;padding:10px 8px;gap:6px}.motion-channels input{flex-shrink:0}

.playback-mode-options{display:flex;gap:8px}.playback-mode-options label{flex:1;min-width:0;display:flex;align-items:center;justify-content:center;gap:7px;padding:11px 7px;border:1px solid #30394c;border-radius:9px;background:#1a202d;color:#a6b4ca;font-size:12px;cursor:pointer;transition:background .15s,border-color .15s}.playback-mode-options label.selected{background:#252e49;border-color:#6676b8;color:#e0e5ff}.playback-mode-options input{appearance:auto;accent-color:#94a2ff;width:14px;height:14px;margin:0;padding:0;flex-shrink:0}.playback-mode-options label:has(input:disabled){opacity:.5;cursor:default}.playback-mode-options label:focus-within{outline:2px solid #7d8cff;outline-offset:2px}
.device-actions{display:flex;gap:8px}.device-actions>.connect-button{flex:1;min-width:0}
.audio-caption.pos-top-left{top:clamp(24px,6%,60px);bottom:auto;left:clamp(24px,4%,48px);transform:none;text-align:left}
.audio-caption.pos-top-center{top:clamp(24px,6%,60px);bottom:auto;left:50%;transform:translateX(-50%);text-align:center}
.audio-caption.pos-top-right{top:clamp(24px,6%,60px);bottom:auto;left:auto;right:clamp(24px,4%,48px);transform:none;text-align:right}
.audio-caption.pos-middle-left{top:50%;bottom:auto;left:clamp(24px,4%,48px);transform:translateY(-50%);text-align:left}
.audio-caption.pos-center{top:50%;bottom:auto;left:50%;transform:translate(-50%,-50%);text-align:center}
.audio-caption.pos-middle-right{top:50%;bottom:auto;left:auto;right:clamp(24px,4%,48px);transform:translateY(-50%);text-align:right}
.audio-caption.pos-bottom-left{top:auto;bottom:clamp(24px,6%,60px);left:clamp(24px,4%,48px);transform:none;text-align:left}
.audio-caption.pos-bottom-center{top:auto;bottom:clamp(24px,6%,60px);left:50%;transform:translateX(-50%);text-align:center}
.audio-caption.pos-bottom-right{top:auto;bottom:clamp(24px,6%,60px);left:auto;right:clamp(24px,4%,48px);transform:none;text-align:right}
</style>

<style>


.audio-stage h2{max-width:80%;overflow:hidden;text-overflow:ellipsis;white-space:nowrap}.audio-stage .play-symbol{width:96px;height:96px;font-size:60px;border-radius:28px}
.channel-switches{display:flex;flex-direction:column;gap:10px}.channel-switches label{display:flex;justify-content:space-between;align-items:center;padding:10px 12px;background:#1a202d;border-radius:8px;font-size:13px}.channel-switches input{appearance:none;width:34px;height:20px;border-radius:20px;padding:0;background:#394255;cursor:pointer;position:relative;transition:background .15s}.channel-switches input:before{content:"";position:absolute;left:3px;top:3px;width:12px;height:12px;background:#e6e9f0;border-radius:50%;transition:transform .15s}.channel-switches input:checked{background:#7887ef;border-color:#7887ef}.channel-switches input:checked:before{transform:translateX(14px)}.device-actions{display:flex;gap:8px}.device-actions>.connect-button{flex:1;min-width:0}
.audio-caption.pos-top-left{top:clamp(24px,6%,60px);bottom:auto;left:clamp(24px,4%,48px);transform:none;text-align:left}
.audio-caption.pos-top-center{top:clamp(24px,6%,60px);bottom:auto;left:50%;transform:translateX(-50%);text-align:center}
.audio-caption.pos-top-right{top:clamp(24px,6%,60px);bottom:auto;left:auto;right:clamp(24px,4%,48px);transform:none;text-align:right}
.audio-caption.pos-middle-left{top:50%;bottom:auto;left:clamp(24px,4%,48px);transform:translateY(-50%);text-align:left}
.audio-caption.pos-center{top:50%;bottom:auto;left:50%;transform:translate(-50%,-50%);text-align:center}
.audio-caption.pos-middle-right{top:50%;bottom:auto;left:auto;right:clamp(24px,4%,48px);transform:translateY(-50%);text-align:right}
.audio-caption.pos-bottom-left{top:auto;bottom:clamp(24px,6%,60px);left:clamp(24px,4%,48px);transform:none;text-align:left}
.audio-caption.pos-bottom-center{top:auto;bottom:clamp(24px,6%,60px);left:50%;transform:translateX(-50%);text-align:center}
.audio-caption.pos-bottom-right{top:auto;bottom:clamp(24px,6%,60px);left:auto;right:clamp(24px,4%,48px);transform:none;text-align:right}
</style>


<style>


.audio-stage h2{max-width:80%;overflow:hidden;text-overflow:ellipsis;white-space:nowrap}.audio-stage .play-symbol{width:96px;height:96px;font-size:60px;border-radius:28px}
.playback-controls{display:flex;align-items:center;gap:10px;flex-shrink:0}.playback-controls span{font-size:12px;white-space:nowrap}.playback-controls input[type=range]{padding:0;flex:1;min-width:30px}.playback-controls .volume{max-width:80px}.playback-controls button{display:inline-flex;align-items:center;justify-content:center;min-height:34px;flex-shrink:0;font-size:12px;padding:7px 12px}.playback-order-button svg{width:19px;height:19px}.device-actions{display:flex;gap:8px}.device-actions>.connect-button{flex:1;min-width:0}
.audio-caption.pos-top-left{top:clamp(24px,6%,60px);bottom:auto;left:clamp(24px,4%,48px);transform:none;text-align:left}
.audio-caption.pos-top-center{top:clamp(24px,6%,60px);bottom:auto;left:50%;transform:translateX(-50%);text-align:center}
.audio-caption.pos-top-right{top:clamp(24px,6%,60px);bottom:auto;left:auto;right:clamp(24px,4%,48px);transform:none;text-align:right}
.audio-caption.pos-middle-left{top:50%;bottom:auto;left:clamp(24px,4%,48px);transform:translateY(-50%);text-align:left}
.audio-caption.pos-center{top:50%;bottom:auto;left:50%;transform:translate(-50%,-50%);text-align:center}
.audio-caption.pos-middle-right{top:50%;bottom:auto;left:auto;right:clamp(24px,4%,48px);transform:translateY(-50%);text-align:right}
.audio-caption.pos-bottom-left{top:auto;bottom:clamp(24px,6%,60px);left:clamp(24px,4%,48px);transform:none;text-align:left}
.audio-caption.pos-bottom-center{top:auto;bottom:clamp(24px,6%,60px);left:50%;transform:translateX(-50%);text-align:center}
.audio-caption.pos-bottom-right{top:auto;bottom:clamp(24px,6%,60px);left:auto;right:clamp(24px,4%,48px);transform:none;text-align:right}
</style>

<style src="./workspace.css"></style>
