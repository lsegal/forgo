import re,sys,statistics as st,collections
rows=collections.defaultdict(list)
for l in open(sys.argv[1]):
    m=re.match(r'R=\d+ V=(\S+) L=(\S+) (.*)',l)
    if not m: continue
    v,lab,rest=m.groups()
    d={}
    mm=re.search(r'([\d.]+) ms\s+([\d.]+) ms cpu\s+(\d+) GCs\s+([\d.]+) ms max pause\s+([\d.]+) MB peak',rest)
    if mm: d.update(wall=float(mm[1]),cpu=float(mm[2]),gcs=float(mm[3]),pause=float(mm[4]),rss=float(mm[5]))
    for k,x in re.findall(r'(\w+)=([\d.]+)',rest):
        if k=='wall_ms':d['wall']=float(x)
        elif k=='cpu_ms':d['cpu']=float(x)
        elif k in('gcs','p99_ms'):d[k]=float(x)
        elif k.startswith('tr_') or k in('assist_ms','dedicated_ms','idle_ms'):d[k]=float(x)
    rows[(lab,v)].append(d)
labs=sorted({k[0] for k in rows},key=lambda x:(x.split('-g')[0],x))
vs=['base','P1','P2','noidle','idle1','assist16k','assist256k']
def med(l,k):
    x=[r[k] for r in l if k in r]; return st.median(x) if x else float('nan')
print("| workload | variant | wall ms (med) | Δwall | cpu ms | Δcpu | GCs | assist ms | bg ms | idle ms | p99 ms |")
print("|---|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|")
for lab in labs:
    b=rows.get((lab,'base'))
    if not b: continue
    bw,bc=med(b,'wall'),med(b,'cpu')
    for v in vs:
        l=rows.get((lab,v))
        if not l: continue
        w,c=med(l,'wall'),med(l,'cpu')
        print(f"| {lab} | {v} | {w:.1f} | {100*(w/bw-1):+.1f}% | {c:.1f} | {100*(c/bc-1):+.1f}% | {med(l,'gcs'):.0f} | {med(l,'tr_assist'):.1f} | {med(l,'tr_bg'):.1f} | {med(l,'tr_idle'):.1f} | {med(l,'p99_ms'):.3f} |")
