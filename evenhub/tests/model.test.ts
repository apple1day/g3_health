import { describe, expect, it } from 'vitest';
import { normalizeOrigin, parseEnvelope, parseSnapshot } from '../src/model';
import { demoSnapshot } from '../src/demo';
const sample=demoSnapshot(new Date('2026-11-09T02:00:00Z'));
describe('snapshot validation',()=>{
  it('accepts omitted optional null fields from Swift JSONEncoder',()=>{const value=structuredClone(sample);delete (value.activity as Partial<typeof value.activity>).moveMinutes;expect(parseSnapshot(value).activity.moveMinutes).toBeNull();});
  it('rejects NaN, negative, and nonnumeric metrics',()=>{for(const invalid of [NaN,Infinity,-1,'42']){const value=structuredClone(sample);(value.activity as unknown as Record<string,unknown>).steps=invalid;expect(()=>parseSnapshot(value)).toThrow();}});
  it('rejects incomplete, invalid-date, and unknown-zone payloads',()=>{expect(()=>parseSnapshot({})).toThrow();for(const patch of [{generatedAt:'not-a-date'},{generatedAt:'2026-02-30T00:00:00Z'},{generatedAt:'2026-11-09T24:00:00Z'},{day:'2026-02-30'},{timeZone:'not-a-zone'},{day:'2026-13-99'},{schemaVersion:2}])expect(()=>parseSnapshot({...sample,...patch})).toThrow();});
  it('rejects reversed periods and impossible zero heart rate',()=>{const value=structuredClone(sample);value.sleep.endedAt='2020-01-01T00:00:00Z';expect(()=>parseSnapshot(value)).toThrow();value.sleep.endedAt=sample.sleep.endedAt;value.heartRate.bpm=0;expect(()=>parseSnapshot(value)).toThrow();});
  it('accepts a historical day rebuilt later and retains its original bucket',()=>{
    const value={...sample,dataMode:'healthkit',timeZone:'UTC',day:'2026-11-08',generatedAt:'2026-11-11T02:00:00Z'};
    const result=parseEnvelope({snapshot:value,receivedAt:'2026-11-11T02:00:01Z'}).snapshot;
    expect(result.day).toBe('2026-11-08');
    expect(result.generatedAt).toBe('2026-11-11T02:00:00Z');
  });
  it.each([
    ['Asia/Shanghai','2026-11-10T16:00:00Z','2026-11-11','2026-11-12'],
    ['America/Los_Angeles','2026-11-11T03:00:00Z','2026-11-10','2026-11-11'],
    ['America/New_York','2026-03-09T03:59:59.999Z','2026-03-08','2026-03-09'],
    ['America/New_York','2026-11-02T04:59:59.999Z','2026-11-01','2026-11-02'],
  ])('checks future buckets using %s at %s',(timeZone,generatedAt,day,futureDay)=>{
    expect(parseSnapshot({...sample,timeZone,generatedAt,day}).day).toBe(day);
    expect(()=>parseSnapshot({...sample,timeZone,generatedAt,day:futureDay})).toThrow();
  });
  it('rejects dates outside the server protocol range',()=>{
    for(const patch of [{day:'1999-12-31'},{generatedAt:'2201-01-01T00:00:00Z'},{timeZone:'Local'}]) {
      expect(()=>parseSnapshot({...sample,...patch})).toThrow();
    }
  });
  it('retains daily heart-rate aggregates without inventing an instantaneous measurement',()=>{
    const value={...sample,heartRate:{status:'ok',averageBpm:72.5,minimumBpm:55,maximumBpm:120}};
    expect(parseSnapshot(value).heartRate).toEqual({status:'ok',bpm:null,measuredAt:null,averageBpm:72.5,minimumBpm:55,maximumBpm:120});
  });
  it('accepts absent, null, or partially populated daily heart-rate fields',()=>{
    expect(parseSnapshot({...sample,heartRate:{status:'empty'}}).heartRate.averageBpm).toBeNull();
    expect(parseSnapshot({...sample,heartRate:{status:'empty',averageBpm:null,minimumBpm:null,maximumBpm:null}}).heartRate.maximumBpm).toBeNull();
    for(const field of ['averageBpm','minimumBpm','maximumBpm']) {
      expect(parseSnapshot({...sample,heartRate:{status:'ok',[field]:70}}).heartRate).toHaveProperty(field,70);
    }
  });
  it('rejects invalid daily heart-rate values and inconsistent limits',()=>{
    for(const field of ['averageBpm','minimumBpm','maximumBpm']) {
      for(const invalid of [NaN,Infinity,-1,0,'72',true]) {
        expect(()=>parseSnapshot({...sample,heartRate:{status:'ok',[field]:invalid}})).toThrow();
      }
    }
    for(const limits of [{minimumBpm:90,maximumBpm:80},{minimumBpm:80,averageBpm:70},{averageBpm:90,maximumBpm:80}]) {
      expect(()=>parseSnapshot({...sample,heartRate:{status:'ok',...limits}})).toThrow();
    }
  });
  it('rejects a heart-rate value without the actual sample timestamp',()=>{const value=structuredClone(sample);value.heartRate.measuredAt=null;expect(()=>parseSnapshot(value)).toThrow();});
  it('refuses to label backend demo data as real',()=>{expect(()=>parseEnvelope({snapshot:sample,receivedAt:sample.generatedAt})).toThrow('演示数据');const value={...sample,dataMode:'healthkit'};expect(parseEnvelope({snapshot:value,receivedAt:sample.generatedAt}).snapshot.dataMode).toBe('healthkit');});
});
describe('connection configuration',()=>{
  it('allows HTTPS and local-development origins',()=>{expect(normalizeOrigin(' https://health.example.com/ ')).toBe('https://health.example.com');expect(normalizeOrigin('http://192.168.1.8:8787')).toBe('http://192.168.1.8:8787');expect(normalizeOrigin('http://localhost:8787')).toBe('http://localhost:8787');});
  it('rejects public HTTP, credentials and URL-carried tokens',()=>{for(const url of ['http://example.com','http://127.evil.example','http://10.evil.example','http://192.168.evil.example','http://172.16.evil.example','https://token@example.com','https://example.com?token=abc','https://example.com/#token','https://example.com/v1','file:///tmp/data'])expect(()=>normalizeOrigin(url)).toThrow();});
});
