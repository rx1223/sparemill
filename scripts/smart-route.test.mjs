import { readFileSync } from 'node:fs'
import test from 'node:test'
import assert from 'node:assert/strict'

// Exercise the exact JavaScript shipped by the reusable workflow.
const workflow = readFileSync(new URL('../.github/workflows/route.yml', import.meta.url), 'utf8')
const source = workflow.match(/          async function decide\([\s\S]*?\n          }\n/)[0]
const { decide } = await import('data:text/javascript,' + encodeURIComponent('export ' + source))
const base = {
  COUNT:'8', WINDOW:'15', ROUTE_KEY:'main', GITHUB_REPOSITORY:'org/project',
  GITHUB_RUN_ID:'123', GITHUB_RUN_ATTEMPT:'2', ALLOW_PR:'true', GITHUB_EVENT_NAME:'pull_request'
}
const event = {
  repository:{id:9, private:true, full_name:'org/project',default_branch:'main'},sender:{type:'User'},
  pull_request:{base:{repo:{id:9},ref:'main'},head:{repo:{id:9},sha:'a'.repeat(40),ref:'test'},user:{type:'User'}}
}
const job = {id:42,status:'in_progress',run_id:123,run_attempt:2,started_at:new Date(0).toISOString(),name:'placement / sparemill-route-v2-main-8-15'}
const ready = i=>({state:'success',creator:{type:'Bot',login:'sparemill[bot]'},context:'sparemill/route/123/2/42',
  description:'sparemill-jit-123-2-42-' + i.toString(16).padStart(16,'0')})
const preparing = {...ready(1), description:'preparing'}
async function simulate(messages, options={}) {
  let time=0, reads=0
  const route=await decide({...base,...options.env},options.event||event,async (path,timeout)=>{
    reads++
    assert.ok(timeout>0 && timeout<=8000)
    if (path.includes('/actions/runs/123/jobs?')) {
      if (options.lookup) return options.lookup(time, ms => {time+=ms}, timeout)
      return {jobs: options.jobs || [job]}
    }
    assert.ok(path.startsWith('/repos/org/project/commits/'+'a'.repeat(40)+'/statuses?'))
    return messages(time, ms=>{time+=ms})
  },()=>time,ms=>{ time+=ms })
  assert.equal(new Set(route.runners.filter(label=>label!=='ubuntu-latest')).size,route.runners.filter(label=>label!=='ubuntu-latest').length)
  return {...route,reads,time}
}
const hosted = Array(8).fill('ubuntu-latest')
const fast = {env:{WINDOW:'11'}}
test('short route uses the 15s coordinator marker and keeps the fastest eight-shard placement', async()=>{
  const plan=await simulate(t=>t<6500 ? [preparing] : t<7400 ? [ready(1)] : [ready(1),ready(2)],fast)
  assert.equal(plan.reason,'mixed')
  assert.deepEqual(plan.runners,[ready(1).description,ready(2).description,...hosted.slice(2)])
  assert.ok(plan.time<=9500)
  const full=await simulate(()=>hosted.map((_,i)=>ready(i+1)),fast)
  assert.equal(full.reason,'local')
  assert.equal(full.time,0)
  assert.match(workflow,/inputs\.wait-seconds < 15 && 15 \|\| inputs\.wait-seconds/)
})
test('short route counts setup and HTTP latency against the deadline, never using late or stale labels',async()=>{
  const offline=await simulate(()=>[],fast)
  assert.equal(offline.time,11000)
  assert.equal(offline.reason,'no-coordinator-response')
  assert.ok(offline.reads<=14)
  const delayed=await simulate(()=>[preparing, {...ready(1),context:'sparemill/route/123/1/42'}],
    {...fast,jobs:[{...job,started_at:new Date(-3200).toISOString()}]})
  assert.equal(delayed.time,7800)
  assert.equal(delayed.reason,'queue-timeout')
  assert.deepEqual(delayed.runners,hosted)
  const late=await simulate((t,advance)=>{advance(11000-t);return [ready(1)]},fast)
  assert.deepEqual(late.runners,hosted)
  for(const window of ['9','11.1','301']){
    const invalid=await simulate(()=>[ready(1)],{env:{WINDOW:window}})
    assert.equal(invalid.reason,'invalid-input')
    assert.equal(invalid.reads,0)
  }
})
test('short route retries transient reads but does not discard confirmed slots',async()=>{
  const limits=[]
  const plan=await simulate(t=>{
    if(t>=4500) throw new DOMException('timed out','TimeoutError')
    return [ready(1)]
  },{...fast,lookup(t,advance,limit){
    limits.push(limit)
    if(limits.length<3){advance(limit);throw new DOMException('timed out','TimeoutError')}
    return {jobs:[job]}
  }})
  assert.deepEqual(limits,[1800,1800,1800])
  assert.deepEqual(plan.runners,[ready(1).description,...hosted.slice(1)])
  assert.ok(plan.time<=6000)
})
test('offline, rejected PR, and queue timeout each choose a single hosted target per shard', async ()=>{
  const offline=await simulate(()=>[])
  assert.deepEqual(offline.runners,hosted)
  assert.equal(offline.reason,'no-coordinator-response')
  assert.equal(offline.time,15000)
  for (const options of [
    {env:{ALLOW_PR:'false'}},
    {event:{...event,pull_request:{...event.pull_request,head:{repo:{id:5}}}}},
    {event:{...event,pull_request:{...event.pull_request,base:{ref:'release',repo:{id:9}}}}}
  ]) {
    const denied=await simulate(()=>[ready(1)],options)
    assert.deepEqual(denied.runners,hosted)
    assert.equal(denied.reason,'pr-ineligible')
    assert.equal(denied.reads,0)
  }
  const slow=await simulate(()=>[preparing])
  assert.deepEqual(slow.runners,hosted)
  assert.equal(slow.reason,'queue-timeout')
})
test('late readiness cannot create a second execution or redirect a committed plan',async()=>{
  const late=await simulate((t,advance)=>{if(t===10000){advance(5000);return [ready(1)]} return [preparing]})
  assert.equal(late.reason,'queue-timeout')
  assert.deepEqual(late.runners,hosted)
  const early=await simulate((t,advance)=>{if(t===10000){advance(4999);return [ready(1)]} return [preparing]})
  assert.equal(early.reason,'mixed')
  assert.deepEqual(early.runners,[ready(1).description,...hosted.slice(1)])
})
test('only valid, ready, distinct slots for this job and attempt can enter the matrix',async()=>{
  const mixed=await simulate(()=>[ready(2),ready(2),ready(3),preparing,
    {...ready(4),state:'error'}, {...ready(5),context:'sparemill/route/123/1/42'},
    {...ready(6),description:'self-hosted'}, {...ready(7),description:ready(7).description+'\n'},
    {...ready(8),creator:{login:'github-actions[bot]',type:'Bot'}}])
  assert.equal(mixed.reason,'mixed')
  assert.deepEqual(mixed.runners,[ready(2).description,ready(3).description,...hosted.slice(2)])
  const all=await simulate(()=>hosted.map((_,i)=>ready(i)))
  assert.equal(all.reason,'local')
  assert.equal((await simulate(()=>[],{jobs:[job,job]})).reason,'ambiguous-route')
  assert.equal((await simulate(()=>[ready(1)],{jobs:[{...job,run_attempt:1}]})).reason,'no-coordinator-response')
})
test('first run stays compatible and a full rerun requires its own route, signal and unused labels', async () => {
  const original = {...job, id:41, run_attempt:1, name:job.name.replace('v2-', 'v1-')}
  const old = {...ready(1), context:'sparemill/route/123/1/41', description:'sparemill-jit-123-1-41-0000000000000001'}
  const first = await simulate(() => [old,ready(1)], {env:{GITHUB_RUN_ATTEMPT:'1'},jobs:[original]})
  assert.deepEqual(first.runners, [old.description, ...hosted.slice(1)])
  const retry = await simulate(() => [old, {...old, context:ready(1).context}, ready(2)], {jobs:[original,job]})
  assert.deepEqual(retry.runners, [ready(2).description, ...hosted.slice(1)])
  const stale = await simulate(() => [ready(2)], {jobs:[{...job, name:original.name}]})
  assert.deepEqual(stale.runners, hosted)
  const forced = await simulate(() => [ready(2)], {env:{HOSTED_ONLY:'true'}})
  assert.deepEqual(forced.runners, hosted)
  assert.equal(forced.reads, 0)
})
test('two six-core devices leave two hosted shards or none with a one-core minimum', async () => {
  // Match TestSmartSchedulingSimulation. The Coordinator probes four registrations
  // at 5s and the remaining two or four at 10s. Earlier statuses stay visible.
  for (const count of [6, 8]) {
    const statuses = Array.from({length: count}, (_, i) => ready(i + 1))
    const plan = await simulate(t => {
      if (t < 5000) return []
      return [...statuses.slice(0, t < 10000 ? 4 : count), preparing]
    })
    assert.equal(plan.reason, count === 8 ? 'local' : 'mixed')
    assert.deepEqual(plan.runners, [...statuses.map(s => s.description), ...hosted.slice(count)])
  }
})
test('collect staggered capacity once, without reordering labels or restarting the window', async () => {
  const plan = await simulate(t => {
    if (t >= 10000) return [ready(4)]
    if (t >= 8000) return [ready(3), ready(2)]
    if (t >= 1000) return [ready(2), ready(1), ready(2)]
    return [ready(1)]
  })
  assert.equal(plan.reason, 'mixed')
  assert.deepEqual(plan.runners, [ready(1).description, ready(2).description, ready(3).description, ...hosted.slice(3)])
  assert.equal(plan.time, 10000)
})
test('no delay for single jobs or a full matrix, stop polling when the last slot arrives', async () => {
  const single = await simulate(() => [ready(1)], {
    env: {COUNT: '1'}, jobs: [{...job, name: 'sparemill-route-v2-main-1-15'}]
  })
  assert.equal(single.reason, 'local')
  assert.equal(single.time, 0)
  const full = await simulate(() => hosted.map((_, i) => ready(i)))
  assert.equal(full.time, 0)
  const fills = await simulate(t => t ? hosted.map((_, i) => ready(i)) : [ready(1)])
  assert.equal(fills.reason, 'local')
  assert.ok(fills.time > 0 && fills.time < 10000)
})
test('respect the original deadline even when collecting or waiting on a slow API', async () => {
  const partial = await simulate(t => t < 10000 ? [preparing] : [ready(1)])
  assert.equal(partial.time, 15000)
  assert.equal(partial.reason, 'mixed')
  const late = await simulate((t, advance) => {
    if (t === 0) return [ready(1)]
    advance(10000 - t)
    return [ready(2)]
  })
  assert.deepEqual(late.runners, [ready(1).description, ...hosted.slice(1)])
  assert.equal(late.time, 10000)
})
test('retain ready slots on a follow-up read failure, still surface initial lookup errors', async () => {
  const fail = () => { throw new Error('lookup failed') }
  const partial = await simulate(t => t === 0 ? [ready(1)] : fail())
  assert.equal(partial.reason, 'mixed')
  assert.deepEqual(partial.runners, [ready(1).description, ...hosted.slice(1)])
  assert.equal(partial.reads, 3)
  await assert.rejects(simulate(fail), /lookup failed/)
})
test('retry transient reads before placement without extending the total budget', async () => {
  const timeout = () => new DOMException('timed out', 'TimeoutError')
  let jobs = 0, statuses = 0
  const route = await simulate(() => {
    if (++statuses === 1) throw Object.assign(new Error('unavailable'), {status: 503})
    return [ready(1), ready(2)]
  }, {lookup(t, advance, limit) {
    if (++jobs === 1) {
      advance(limit)
      throw timeout()
    }
    return {jobs: [job]}
  }})
  assert.equal(route.reason, 'mixed')
  assert.deepEqual(route.runners, [ready(1).description, ready(2).description, ...hosted.slice(2)])
  assert.equal(route.time, 15000)
  assert.equal(jobs, 2)
  let reads = 0
  await assert.rejects(simulate(() => { reads++; throw timeout() }), /timed out/)
  assert.equal(reads, 3)
  const limits = []
  await assert.rejects(simulate(() => [], {lookup(t, advance, limit) {
    limits.push(limit)
    advance(limit)
    throw timeout()
  }}), /timed out/)
  assert.deepEqual(limits, [8000, 6000])
})
test('do not retry denied or rate-limited reads, or delay a plan with ready runners', async () => {
  for (const status of [401, 403, 404, 429]) {
    let reads = 0
    await assert.rejects(simulate(() => {
      reads++
      throw Object.assign(new Error('denied'), {status})
    }), /denied/)
    assert.equal(reads, 1)
  }
  const partial = await simulate(t => {
    if (t === 0) return [ready(1)]
    throw new DOMException('timed out', 'TimeoutError')
  })
  assert.equal(partial.reads, 3)
  assert.deepEqual(partial.runners, [ready(1).description, ...hosted.slice(1)])
})
test('recover from a network error but respect server backoff', async () => {
  let attempts = 0
  const route = await simulate(() => {
    if (++attempts === 1) throw Object.assign(new Error('network'), {network: true})
    return hosted.map((_, i) => ready(i))
  })
  assert.equal(route.reason, 'local')
  assert.equal(attempts, 2)
  let denied = 0
  await assert.rejects(simulate(() => {
    denied++
    throw Object.assign(new Error('wait'), {status: 503, backoff: true})
  }), /wait/)
  assert.equal(denied, 1)
})
