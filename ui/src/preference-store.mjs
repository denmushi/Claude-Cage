// All writers for the same preference key must use the same origin-wide lock.
// IndexedDB read/write transactions provide a serialized fallback on engines
// without Web Locks. Never fall back to an unlocked read/modify/write.
function indexedDBLock(indexedDB, operation) {
  return new Promise((resolve,reject)=>{
    if (!indexedDB) {reject(new Error("storage"));return;}
    let request,finished=false;
    try { request=indexedDB.open("cage-preference-locks",1); }
    catch {reject(new Error("storage"));return;}
    const fail=()=>{if(!finished){finished=true;reject(new Error("storage"));}};
    request.onupgradeneeded=()=>{if(!request.result.objectStoreNames.contains("mutex"))request.result.createObjectStore("mutex");};
    request.onerror=fail; request.onblocked=fail;
    request.onsuccess=()=>{
      const db=request.result;
      if(finished){db.close();return;}
      db.onversionchange=()=>db.close();
      let transaction,read,result,performed=false;
      try { transaction=db.transaction("mutex","readwrite");read=transaction.objectStore("mutex").get("lock"); }
      catch {db.close();fail();return;}
      const done=()=>{db.close();if(finished)return;finished=true;if(performed)resolve(result);else reject(new Error("storage"));};
      transaction.oncomplete=done; transaction.onabort=done;
      // The synchronous callback runs while the exclusive transaction is live.
      read.onsuccess=()=>{
        try {result=operation();performed=true;}
        catch(error){result={error:error?.message||"storage"};performed=true;}
      };
    };
  });
}

export function withPreferenceLock(key, operation, {locks=globalThis.navigator?.locks,indexedDB=globalThis.indexedDB}={}) {
  if (typeof locks?.request === "function") return locks.request(`cage-preference:${key}`,{mode:"exclusive"},operation);
  return indexedDBLock(indexedDB,operation);
}

// A transform receives the latest persisted value, never a window's cached
// copy. Reading, modifying and writing all happen inside the lock callback.
export async function transactPreference({key,scope,decode,encode,transform,storage=()=>globalThis.localStorage,
  lock=withPreferenceLock,isCurrent=()=>true}) {
  try {
    return await lock(key,()=>{
      if(!isCurrent())return {error:"storage"};
      let target,previous;
      try {target=storage();previous=decode(target.getItem(key),scope,{strict:true});}
      catch {return {error:"storage"};}
      let next;
      try {next=transform(previous);}
      catch(error){return {error:error?.message||"storage"};}
      if(next && typeof next.then==="function")return {error:"storage"};
      if(next===previous)return {ok:true};
      if(!isCurrent())return {error:"storage"};
      try {target.setItem(key,encode(scope,next));}
      catch{return {error:"storage"};}
      return {ok:true};
    });
  } catch {return {error:"storage"};}
}
