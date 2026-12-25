export type SubtitleCue={start_ms:number;end_ms:number;original:string;translation:string};

export function displayExternalCues(cues:SubtitleCue[]):SubtitleCue[]{
 return cues
  .map(cue=>({...cue,original:cue.original.trim(),translation:(cue.translation||'').trim()}))
  .filter(cue=>cue.original!==''||cue.translation!=='');
}

const withoutAnnotations=(text:string)=>text.replace(/\[[^\[\]\r\n]*\]|［[^［］\r\n]*］/gu,' ').trim();

const words=new Intl.Segmenter('zh',{granularity:'word'});

// Old caches have only one timestamp pair for an entire passage.
function parts(text:string,count:number):string[]{
 if(count<=1)return [text];
 const cuts=[...words.segment(text)].filter(w=>w.isWordLike&&w.index>0).map(w=>w.index);
 const result:string[]=[];
 let start=0;
 for(let i=1;i<count;i++){
  const target=text.length*i/count;
  const next=cuts.filter(n=>n>start).reduce((a,b)=>Math.abs(b-target)<Math.abs(a-target)?b:a,Infinity);
  if(!Number.isFinite(next))break;
  result.push(text.slice(start,next).trim());
  start=next;
 }
 result.push(text.slice(start).trim());
 return result;
}

// Consecutive recognition windows share one second of audio.
function singleTrack(cues:SubtitleCue[]):SubtitleCue[]{
 const track:SubtitleCue[]=[];
 // A short fragment from the previous window can sit entirely inside
 // the next phrase. Show distinct fragments first and keep the remaining time.
 const ordered=[...cues].sort((a,b)=>a.end_ms-b.end_ms||a.start_ms-b.start_ms);
 for(const cue of ordered){
  if(cue.end_ms<=cue.start_ms||!withoutAnnotations(cue.translation))continue;
  const prev=track[track.length-1];
  const current={...cue};
  if(prev&&prev.end_ms>current.start_ms){
   if(prev.start_ms>=current.start_ms){
    if(current.translation.includes(prev.translation)){
     track.pop();
     current.start_ms=Math.max(current.start_ms,track.at(-1)?.end_ms??0);
    }else current.start_ms=prev.end_ms;
   }else prev.end_ms=current.start_ms;
  }
  if(current.end_ms>current.start_ms)track.push(current);
 }
 return track;
}

export function displaySubtitleCues(cues:SubtitleCue[]):SubtitleCue[]{
 const track:SubtitleCue[]=[];
 for(const cue of singleTrack(cues)){
  const original=withoutAnnotations(cue.original);
  const duration=cue.end_ms-cue.start_ms;
  const lines=withoutAnnotations(cue.translation)
   .split(/\r?\n|(?<=[。！？!?])/u)
   .map(text=>text.replace(/(?<=\p{Script=Han})\s*[，、；：…,;:]+\s*(?=\p{Script=Han})/gu,'')
    .replace(/[，。！？、；：…,!?;:]+|(?<!\d)\.|\.(?!\d)/gu,' ').replace(/\s+/gu,' ').trim())
   .filter(Boolean);
  if(!lines.length)continue;
  if(duration<lines.length)lines.splice(0,lines.length,lines.join(' '));
  const length=lines.join('').length;
  const sentences=lines.flatMap(text=>{
   const ms=duration*text.length/length;
   const count=Math.min(Math.floor(ms/1300),Math.max(Math.ceil(text.length/18),Math.ceil(ms/5500),1),Math.floor(text.length/6));
   return parts(text,count);
  });
  const originals=parts(original,sentences.length);
  const weights=sentences.map(text=>Math.max(1,Array.from(text).length));
  const total=weights.reduce((a,b)=>a+b,0);
  let elapsed=0,start=cue.start_ms;
  sentences.forEach((translation,i)=>{
   elapsed+=weights[i];
   const end=i===sentences.length-1?cue.end_ms:Math.min(cue.end_ms-(sentences.length-1-i),Math.max(start+1,cue.start_ms+Math.round(duration*elapsed/total)));
   const result={...cue,original:originals[i]||'',start_ms:start,end_ms:end,translation};
   track.push(result);
   start=end;
  });
 }
 return track;
}
