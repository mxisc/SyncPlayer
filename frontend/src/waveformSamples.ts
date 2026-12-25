import type {Action} from './timeline';

// Keep the ends and extrema of each pixel column in chronological order so
// dense regions retain spikes and isolated points still connect across gaps.
export function waveformSamples(points:Action[],first:number,end:number,columnAt:(at:number)=>number):Action[]{
 const samples:Action[]=[];
 for(let i=first;i<end;){
  const column=columnAt(points[i].at);
  const from=i;
  let low=i,high=i;
  do {
   if(points[i].pos<points[low].pos)low=i;
   if(points[i].pos>points[high].pos)high=i;
   i++;
  } while(i<end&&columnAt(points[i].at)===column);
  const indexes=[from,low,high,i-1].sort((a,b)=>a-b);
  indexes.forEach((index,j)=>{if(j===0||index!==indexes[j-1])samples.push(points[index])});
 }
 return samples;
}
