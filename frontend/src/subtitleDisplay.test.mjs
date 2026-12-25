import {test} from 'node:test';
import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import ts from 'typescript';
const source=readFileSync(new URL('./subtitleDisplay.ts',import.meta.url),'utf8');
const compiled=ts.transpileModule(source,{compilerOptions:{target:ts.ScriptTarget.ES2022,module:ts.ModuleKind.ESNext}}).outputText;
const {displaySubtitleCues,displayExternalCues}=await import('data:text/javascript;base64,'+Buffer.from(compiled).toString('base64'));
const cue=(start_ms,end_ms,translation)=>({start_ms,end_ms,translation,original:'We left the house early and reached the station just before the train arrived.'});

test('a cached passage advances both languages inside its original time window',()=>{
 const c=cue(2000,18460,'我们很早就离开了家沿着街道一直往前走终于在列车到达之前赶到了车站');
 const out=displaySubtitleCues([c]);
 assert.ok(out.length>=3);
 assert.equal(out[0].start_ms,2000);
 assert.equal(out.at(-1).end_ms,18460);
 assert.equal(out.map(x=>x.translation).join(''),c.translation);
 assert.equal(out.map(x=>x.original).join(' '),c.original);
 for(let i=1;i<out.length;i++)assert.equal(out[i-1].end_ms,out[i].start_ms);
});
test('overlapping windows never stack, gaps stay blank, external subtitles stay intact',()=>{
 const input=[cue(400,3000,'第一句'),cue(2000,5000,'第二句'),cue(6000,7200,'第三句')];
 const out=displaySubtitleCues(input);
 assert.deepEqual(out.map(c=>[c.start_ms,c.end_ms]),[[400,2000],[2000,5000],[6000,7200]]);
 assert.equal(input[0].end_ms,3000);
 assert.deepEqual(displayExternalCues(input),input);
});
test('short phrases and manually separated lines keep their boundaries',()=>{
 const out=displaySubtitleCues([cue(50,1550,'早安'),cue(2300,6500,'你好\n再见')]);
 assert.deepEqual(out.map(c=>[c.translation,c.start_ms,c.end_ms]),[['早安',50,1550],['你好',2300,4400],['再见',4400,6500]]);
});
test('distinct nested fragments stay inside their own timestamps',()=>{
 const out=displaySubtitleCues([cue(0,4000,'请稍等'),cue(400,1000,'好的')]);
 assert.deepEqual(out.map(c=>[c.translation,c.start_ms,c.end_ms]),[['好的',400,1000],['请稍等',1000,4000]]);
});
