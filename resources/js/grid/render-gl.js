import { resolveTile } from "./scene.js";

// One fullscreen triangle; the fragment shader finds each pixel's box, its
// tile through the page table, and its bit or density in the atlases.
const VS = `#version 300 es
void main(){vec2 p=vec2((gl_VertexID<<1)&2,gl_VertexID&2);gl_Position=vec4(p*2.-1.,0,1);}`;

const FS = `#version 300 es
precision highp float;precision highp int;precision highp usampler2D;
uniform usampler2D uBits,uPage;uniform sampler2D uDens;
uniform ivec2 uO,uPt;uniform vec2 uOf;uniform float uP,uDpr,uH;uniform int uK,uFxN;
uniform ivec3 uHover,uPress,uFocus;uniform vec4 uFx[16];uniform vec3 uC[13];uniform vec4 uA;
out vec4 o;
const float ST[6]=float[6](.035,.1,.24,.46,.7,.94);
int entry(ivec2 c,out int e){ivec2 t=(c>>(6+uK))-uPt;e=-1;
if(any(lessThan(t,ivec2(0)))||any(greaterThanEqual(t,ivec2(64))))return -1;
uint v=texelFetch(uPage,t,0).r;if(v==0u)return -1;e=int(v>>12u);return int(v&4095u)-1;}
uint w32(int s,int i){return texelFetch(uBits,ivec2((s&31)*16+(i&15),(s>>5)*8+(i>>4)),0).r;}
int widx(ivec2 c){ivec2 l=c&63;return((l.y>>3)<<3)|(l.x>>3);}
float bitAt(int s,ivec2 c){ivec2 l=c&63;int i=(widx(c)<<6)|((l.y&7)<<3)|(l.x&7);return float((w32(s,i>>5)>>uint(i&31))&1u);}
uint pc(uint v){v=v-((v>>1u)&0x55555555u);v=(v&0x33333333u)+((v>>2u)&0x33333333u);return(((v+(v>>4u))&0x0f0f0f0fu)*0x01010101u)>>24u;}
float blockAt(int s,ivec2 c){int w=widx(c);return float(pc(w32(s,w*2))+pc(w32(s,w*2+1)))/64.;}
float densAt(int s,int e,ivec2 c){ivec2 l=(c>>e)&63;float q=texelFetch(uDens,ivec2((s&31)*64+l.x,(s>>5)*64+l.y),0).r*255.;
return clamp(q/(e<=3?float(1<<(2*e)):255.),0.,1.);}
float val(int s,int e,ivec2 c){return e==0?blockAt(s,c):densAt(s,e,c);}
float shade(float v){return v<=0.?0.:mix(.06,.94,sqrt(v));}
float sdBox(vec2 p,vec2 b,float r){vec2 q=abs(p)-b+r;return length(max(q,0.))+min(max(q.x,q.y),0.)-r;}
float sdSeg(vec2 p,vec2 a,vec2 b,float w){float l=length(b-a);vec2 d=(b-a)/l;vec2 q=p-(a+b)*.5;
q=mat2(d.x,-d.y,d.y,d.x)*q;q=abs(q)-vec2(l*.5+w*.5,w*.5);return length(max(q,0.))+min(max(q.x,q.y),0.);}
float cov(float d){return clamp(.5-d*uDpr,0.,1.);}
float band(float d,float w){return cov(abs(d)-w*.5);}
bool at(ivec3 s,ivec2 c){return s.z==1&&s.xy==c;}
vec3 boxes(ivec2 c,vec2 f,float P,int s,int e){
vec3 col=uC[0];
vec2 rp=vec2((c.x&7)==0?f.x*P:(c.x&7)==7?(1.-f.x)*P:99.,(c.y&7)==0?f.y*P:(c.y&7)==7?(1.-f.y)*P:99.);
if(min(rp.x,rp.y)<.5)col=mix(col,uC[2],smoothstep(3.,8.,P));
float tac=smoothstep(20.,32.,P),ratio=mix(mix(.92,.75,smoothstep(3.,8.,P)),.7,tac),h=P*ratio*.5,u=h/21.;
float r=mix(min(2.,h*.4),6.*u,tac);vec2 q=(f-.5)*P;float d=sdBox(q,vec2(h),r),inA=cov(d);
if(s<0)return mix(col,uC[1],inA);
if(e>0)return mix(col,mix(uC[4],uC[8],shade(val(s,e,c))),inA);
float on=bitAt(s,c);bool hov=P>=6.&&at(uHover,c),prs=P>=6.&&at(uPress,c),foc=at(uFocus,c);
if(hov)col=mix(col,uC[8],uA.x*band(sdBox(q,vec2(h+4.25*u),10.*u),max(1.5*u,1.)));
if(foc){col=mix(col,uC[8],band(sdBox(q,vec2(h+3.75*u),9.*u),max(2.5*u,1.5)));col=mix(col,uC[0],band(sdBox(q,vec2(h+u),7.*u),2.*u));}
float bw=mix(1.,1.5,tac)*smoothstep(3.5,7.,P);
vec3 fill=prs?uC[10]:on>.5?uC[8]:hov?uC[7]:uC[4];col=mix(col,fill,inA);
if(prs||on<.5){vec3 edge=prs?uC[8]:hov?uC[6]:uC[5];col=mix(col,edge,inA*cov(-d-bw));}
float md=min(sdSeg(q,vec2(-7.2,.4)*u,vec2(-2.4,5.2)*u,3.2*u),sdSeg(q,vec2(-2.4,5.2)*u,vec2(7.2,-5.6)*u,3.2*u));
float ma=cov(md)*smoothstep(11.,20.,P);
if(prs)col=mix(col,uC[8],ma*(on>.5?.9:.32));else if(on>.5)col=mix(col,uC[9],ma);
return col;}
vec3 cluster(ivec2 c,vec2 f,float P,int s,int e){
vec2 g=(vec2(c&7)+f)*P;float B=8.*P;float a=cov(sdBox(g-B*.5,vec2(B*.5-.5),2.));
if(s<0)return mix(uC[0],uC[1],a);
float v=val(s,e,c);return mix(uC[0],uC[8],a*ST[v<=0.?0:int(ceil(min(v,1.)*5.))]);}
vec3 fx(vec3 col,vec2 lc,float P){
float u=P*.7/42.;
for(int i=0;i<16;i++){if(i>=uFxN)break;vec4 x=uFx[i];vec2 d=(lc-x.xy)*P;float t=x.z;int k=int(x.w);
if(k==0){float r=mix(28.,42.,1.-pow(1.-min(t/400.,1.),3.))*u,al=t<400.?mix(1.,uA.z,t/400.):uA.z*max(0.,1.-(t-400.)/260.);
col=mix(col,uC[11],al*band(length(d)-r,mix(2.,1.5,min(t/400.,1.))));}
else if(k==1){float al=t<180.?1.:max(0.,1.-(t-180.)/240.);
col=mix(col,uC[11],al*uA.y*cov(sdBox(d,vec2(30.*u),12.*u))*step(0.,sdBox(d,vec2(21.*u),6.*u)));
col=mix(col,uC[11],al*band(sdBox(d,vec2(23.*u),9.*u),2.));}
else{float al=max(0.,1.-t/1400.),l=length(d);col=mix(col,uC[11],al*.22*cov(l-10.));col=mix(col,uC[11],al*cov(l-3.));}}
return col;}
void main(){
vec2 fp=vec2(gl_FragCoord.x,uH-gl_FragCoord.y),lc=uOf+fp/uP,fl=floor(lc),f=lc-fl;
ivec2 c=uO+ivec2(fl),cn=uO+ivec2(floor(lc+1./uP));float P=uP/uDpr;
bool inW=all(greaterThanEqual(c,ivec2(0)))&&all(lessThan(c,ivec2(32768))),inN=all(greaterThanEqual(cn,ivec2(0)))&&all(lessThan(cn,ivec2(32768)));
if(inW!=inN){o=vec4(uC[12],1);return;}
if(!inW){o=vec4(uC[1],1);return;}
int e;int s=entry(c,e);vec3 col;
if(P>=3.)col=boxes(c,f,P,s,e);
else if(P>=.75)col=cluster(c,f,P,s,e);
else{vec3 base=any(notEqual(c>>12,cn>>12))?uC[3]:uC[0];col=s<0?uC[1]:mix(base,uC[8],shade(val(s,e,c)));}
o=vec4(fx(col,lc-vec2(uO),P),1);}`;

const COLORS = ["canvas", "mat", "rule", "grid", "box", "edge", "edgeHover", "boxHover", "ink", "mark", "press", "amber", "frame"];
const PT = 64;

export class GLRenderer {
  constructor(canvas) {
    const gl = canvas.getContext("webgl2", { antialias: false, alpha: false, depth: false, stencil: false, powerPreference: "high-performance" });
    if (!gl) throw new Error("no webgl2");
    this.canvas = canvas;
    this.gl = gl;
    this.kind = "webgl2";
    this.init();
  }

  init() {
    const gl = this.gl;
    const sh = (type, src) => {
      const s = gl.createShader(type);
      gl.shaderSource(s, src);
      gl.compileShader(s);
      if (!gl.getShaderParameter(s, gl.COMPILE_STATUS) && !gl.isContextLost()) throw new Error(gl.getShaderInfoLog(s));
      return s;
    };
    const p = gl.createProgram();
    gl.attachShader(p, sh(gl.VERTEX_SHADER, VS));
    gl.attachShader(p, sh(gl.FRAGMENT_SHADER, FS));
    gl.linkProgram(p);
    if (!gl.getProgramParameter(p, gl.LINK_STATUS) && !gl.isContextLost()) throw new Error(gl.getProgramInfoLog(p));
    gl.useProgram(p);
    this.u = {};
    for (const n of ["uBits", "uPage", "uDens", "uO", "uPt", "uOf", "uP", "uDpr", "uH", "uK", "uFxN", "uHover", "uPress", "uFocus", "uFx", "uC", "uA"]) this.u[n] = gl.getUniformLocation(p, n);
    gl.bindVertexArray(gl.createVertexArray());
    gl.pixelStorei(gl.UNPACK_ALIGNMENT, 1);
    const tex = (unit, fmt, w, h) => {
      const t = gl.createTexture();
      gl.activeTexture(gl.TEXTURE0 + unit);
      gl.bindTexture(gl.TEXTURE_2D, t);
      gl.texStorage2D(gl.TEXTURE_2D, 1, fmt, w, h);
      for (const k of [gl.TEXTURE_MIN_FILTER, gl.TEXTURE_MAG_FILTER]) gl.texParameteri(gl.TEXTURE_2D, k, gl.NEAREST);
      return t;
    };
    this.tBits = tex(0, gl.R32UI, 512, 256);
    this.tDens = tex(1, gl.R8, 2048, 2048);
    this.tPage = tex(2, gl.R32UI, PT, PT);
    gl.uniform1i(this.u.uBits, 0);
    gl.uniform1i(this.u.uDens, 1);
    gl.uniform1i(this.u.uPage, 2);
    this.page = new Uint32Array(PT * PT);
    this.owner = [new Array(1024), new Array(1024)];
    this.fx = new Float32Array(64);
    this.palette = null;
  }

  // upload copies a tile into its atlas slot when the slot holds another
  // tile or an older version of this one.
  upload(e) {
    const gl = this.gl, d = e.lod === 0 ? 0 : 1, own = this.owner[d][e.slot];
    if (own && own.e === e && own.ver === e.ver) return;
    this.owner[d][e.slot] = { e, ver: e.ver };
    if (d === 0) {
      gl.activeTexture(gl.TEXTURE0);
      gl.texSubImage2D(gl.TEXTURE_2D, 0, (e.slot & 31) * 16, (e.slot >> 5) * 8, 16, 8, gl.RED_INTEGER, gl.UNSIGNED_INT, e.words);
    } else {
      gl.activeTexture(gl.TEXTURE1);
      gl.texSubImage2D(gl.TEXTURE_2D, 0, (e.slot & 31) * 64, (e.slot >> 5) * 64, 64, 64, gl.RED, gl.UNSIGNED_BYTE, e.cells);
    }
  }

  resize(w, h) {
    this.canvas.width = w;
    this.canvas.height = h;
    this.gl.viewport(0, 0, w, h);
  }

  render(sc) {
    const gl = this.gl, u = this.u, cam = sc.cam, dpr = sc.dpr;
    if (gl.isContextLost()) return;
    const k = cam.dataLod(), r = cam.tileRect(k);
    const w = Math.min(PT, r.x1 - r.x0 + 1), h = Math.min(PT, r.y1 - r.y0 + 1);
    this.page.fill(0);
    for (let ty = 0; ty < h; ty++)
      for (let tx = 0; tx < w; tx++) {
        const e = resolveTile(sc.cache, k, r.x0 + tx, r.y0 + ty);
        if (!e) continue;
        this.upload(e);
        this.page[ty * PT + tx] = 1 + e.slot + (e.lod << 12);
      }
    gl.activeTexture(gl.TEXTURE2);
    gl.texSubImage2D(gl.TEXTURE_2D, 0, 0, 0, PT, PT, gl.RED_INTEGER, gl.UNSIGNED_INT, this.page);

    const p = cam.pitch, v = cam.view(), ox = Math.floor(v.x0), oy = Math.floor(v.y0);
    gl.uniform2i(u.uO, ox, oy);
    gl.uniform2f(u.uOf, v.x0 - ox, v.y0 - oy);
    gl.uniform2i(u.uPt, r.x0, r.y0);
    gl.uniform1f(u.uP, p * dpr);
    gl.uniform1f(u.uDpr, dpr);
    gl.uniform1f(u.uH, this.canvas.height);
    gl.uniform1i(u.uK, k);
    const cell = (s) => (s ? [s.x, s.y, 1] : [0, 0, 0]);
    gl.uniform3i(u.uHover, ...cell(sc.hover));
    gl.uniform3i(u.uPress, ...cell(sc.press));
    gl.uniform3i(u.uFocus, ...cell(sc.focusShown ? sc.focus : null));
    const fx = sc.fx, n = Math.min(16, fx.length), now = sc.now;
    for (let i = 0; i < n; i++) {
      const f = fx[fx.length - n + i];
      this.fx.set([f.x + 0.5 - ox, f.y + 0.5 - oy, now - f.t0, f.kind], i * 4);
    }
    gl.uniform1i(u.uFxN, n);
    gl.uniform4fv(u.uFx, this.fx);
    if (this.palette !== sc.palette) {
      this.palette = sc.palette;
      gl.uniform3fv(u.uC, COLORS.flatMap((c) => sc.palette[c]));
      gl.uniform4f(u.uA, sc.palette.ringA, sc.palette.haloA, sc.palette.rippleA, sc.palette.dark);
    }
    gl.drawArrays(gl.TRIANGLES, 0, 3);
  }

  // lost forgets what the atlases hold, so a restored context re-uploads.
  restore() {
    this.init();
  }
}
