import{c}from"./chunk-CJH7MCZP.js";var B=globalThis,K=B.ShadowRoot&&(B.ShadyCSS===void 0||B.ShadyCSS.nativeShadow)&&"adoptedStyleSheets"in Document.prototype&&"replace"in CSSStyleSheet.prototype,Y=Symbol(),pt=new WeakMap,z=class{constructor(t,e,s){if(this._$cssResult$=!0,s!==Y)throw Error("CSSResult is not constructable. Use `unsafeCSS` or `css` instead.");this.cssText=t,this.t=e}get styleSheet(){let t=this.o,e=this.t;if(K&&t===void 0){let s=e!==void 0&&e.length===1;s&&(t=pt.get(e)),t===void 0&&((this.o=t=new CSSStyleSheet).replaceSync(this.cssText),s&&pt.set(e,t))}return t}toString(){return this.cssText}},ut=r=>new z(typeof r=="string"?r:r+"",void 0,Y),L=(r,...t)=>{let e=r.length===1?r[0]:t.reduce((s,i,n)=>s+(o=>{if(o._$cssResult$===!0)return o.cssText;if(typeof o=="number")return o;throw Error("Value passed to 'css' function must be a 'css' function result: "+o+". Use 'unsafeCSS' to pass non-literal values, but take care to ensure page security.")})(i)+r[n+1],r[0]);return new z(e,r,Y)},mt=(r,t)=>{if(K)r.adoptedStyleSheets=t.map(e=>e instanceof CSSStyleSheet?e:e.styleSheet);else for(let e of t){let s=document.createElement("style"),i=B.litNonce;i!==void 0&&s.setAttribute("nonce",i),s.textContent=e.cssText,r.appendChild(s)}},Z=K?r=>r:r=>r instanceof CSSStyleSheet?(t=>{let e="";for(let s of t.cssRules)e+=s.cssText;return ut(e)})(r):r;var{is:Nt,defineProperty:It,getOwnPropertyDescriptor:Ut,getOwnPropertyNames:zt,getOwnPropertySymbols:Lt,getPrototypeOf:Ot}=Object,G=globalThis,gt=G.trustedTypes,jt=gt?gt.emptyScript:"",Dt=G.reactiveElementPolyfillSupport,O=(r,t)=>r,j={toAttribute(r,t){switch(t){case Boolean:r=r?jt:null;break;case Object:case Array:r=r==null?r:JSON.stringify(r)}return r},fromAttribute(r,t){let e=r;switch(t){case Boolean:e=r!==null;break;case Number:e=r===null?null:Number(r);break;case Object:case Array:try{e=JSON.parse(r)}catch{e=null}}return e}},Q=(r,t)=>!Nt(r,t),ft={attribute:!0,type:String,converter:j,reflect:!1,useDefault:!1,hasChanged:Q};Symbol.metadata??=Symbol("metadata"),G.litPropertyMetadata??=new WeakMap;var A=class extends HTMLElement{static addInitializer(t){this._$Ei(),(this.l??=[]).push(t)}static get observedAttributes(){return this.finalize(),this._$Eh&&[...this._$Eh.keys()]}static createProperty(t,e=ft){if(e.state&&(e.attribute=!1),this._$Ei(),this.prototype.hasOwnProperty(t)&&((e=Object.create(e)).wrapped=!0),this.elementProperties.set(t,e),!e.noAccessor){let s=Symbol(),i=this.getPropertyDescriptor(t,s,e);i!==void 0&&It(this.prototype,t,i)}}static getPropertyDescriptor(t,e,s){let{get:i,set:n}=Ut(this.prototype,t)??{get(){return this[e]},set(o){this[e]=o}};return{get:i,set(o){let h=i?.call(this);n?.call(this,o),this.requestUpdate(t,h,s)},configurable:!0,enumerable:!0}}static getPropertyOptions(t){return this.elementProperties.get(t)??ft}static _$Ei(){if(this.hasOwnProperty(O("elementProperties")))return;let t=Ot(this);t.finalize(),t.l!==void 0&&(this.l=[...t.l]),this.elementProperties=new Map(t.elementProperties)}static finalize(){if(this.hasOwnProperty(O("finalized")))return;if(this.finalized=!0,this._$Ei(),this.hasOwnProperty(O("properties"))){let e=this.properties,s=[...zt(e),...Lt(e)];for(let i of s)this.createProperty(i,e[i])}let t=this[Symbol.metadata];if(t!==null){let e=litPropertyMetadata.get(t);if(e!==void 0)for(let[s,i]of e)this.elementProperties.set(s,i)}this._$Eh=new Map;for(let[e,s]of this.elementProperties){let i=this._$Eu(e,s);i!==void 0&&this._$Eh.set(i,e)}this.elementStyles=this.finalizeStyles(this.styles)}static finalizeStyles(t){let e=[];if(Array.isArray(t)){let s=new Set(t.flat(1/0).reverse());for(let i of s)e.unshift(Z(i))}else t!==void 0&&e.push(Z(t));return e}static _$Eu(t,e){let s=e.attribute;return s===!1?void 0:typeof s=="string"?s:typeof t=="string"?t.toLowerCase():void 0}constructor(){super(),this._$Ep=void 0,this.isUpdatePending=!1,this.hasUpdated=!1,this._$Em=null,this._$Ev()}_$Ev(){this._$ES=new Promise(t=>this.enableUpdating=t),this._$AL=new Map,this._$E_(),this.requestUpdate(),this.constructor.l?.forEach(t=>t(this))}addController(t){(this._$EO??=new Set).add(t),this.renderRoot!==void 0&&this.isConnected&&t.hostConnected?.()}removeController(t){this._$EO?.delete(t)}_$E_(){let t=new Map,e=this.constructor.elementProperties;for(let s of e.keys())this.hasOwnProperty(s)&&(t.set(s,this[s]),delete this[s]);t.size>0&&(this._$Ep=t)}createRenderRoot(){let t=this.shadowRoot??this.attachShadow(this.constructor.shadowRootOptions);return mt(t,this.constructor.elementStyles),t}connectedCallback(){this.renderRoot??=this.createRenderRoot(),this.enableUpdating(!0),this._$EO?.forEach(t=>t.hostConnected?.())}enableUpdating(t){}disconnectedCallback(){this._$EO?.forEach(t=>t.hostDisconnected?.())}attributeChangedCallback(t,e,s){this._$AK(t,s)}_$ET(t,e){let s=this.constructor.elementProperties.get(t),i=this.constructor._$Eu(t,s);if(i!==void 0&&s.reflect===!0){let n=(s.converter?.toAttribute!==void 0?s.converter:j).toAttribute(e,s.type);this._$Em=t,n==null?this.removeAttribute(i):this.setAttribute(i,n),this._$Em=null}}_$AK(t,e){let s=this.constructor,i=s._$Eh.get(t);if(i!==void 0&&this._$Em!==i){let n=s.getPropertyOptions(i),o=typeof n.converter=="function"?{fromAttribute:n.converter}:n.converter?.fromAttribute!==void 0?n.converter:j;this._$Em=i;let h=o.fromAttribute(e,n.type);this[i]=h??this._$Ej?.get(i)??h,this._$Em=null}}requestUpdate(t,e,s,i=!1,n){if(t!==void 0){let o=this.constructor;if(i===!1&&(n=this[t]),s??=o.getPropertyOptions(t),!((s.hasChanged??Q)(n,e)||s.useDefault&&s.reflect&&n===this._$Ej?.get(t)&&!this.hasAttribute(o._$Eu(t,s))))return;this.C(t,e,s)}this.isUpdatePending===!1&&(this._$ES=this._$EP())}C(t,e,{useDefault:s,reflect:i,wrapped:n},o){s&&!(this._$Ej??=new Map).has(t)&&(this._$Ej.set(t,o??e??this[t]),n!==!0||o!==void 0)||(this._$AL.has(t)||(this.hasUpdated||s||(e=void 0),this._$AL.set(t,e)),i===!0&&this._$Em!==t&&(this._$Eq??=new Set).add(t))}async _$EP(){this.isUpdatePending=!0;try{await this._$ES}catch(e){Promise.reject(e)}let t=this.scheduleUpdate();return t!=null&&await t,!this.isUpdatePending}scheduleUpdate(){return this.performUpdate()}performUpdate(){if(!this.isUpdatePending)return;if(!this.hasUpdated){if(this.renderRoot??=this.createRenderRoot(),this._$Ep){for(let[i,n]of this._$Ep)this[i]=n;this._$Ep=void 0}let s=this.constructor.elementProperties;if(s.size>0)for(let[i,n]of s){let{wrapped:o}=n,h=this[i];o!==!0||this._$AL.has(i)||h===void 0||this.C(i,void 0,n,h)}}let t=!1,e=this._$AL;try{t=this.shouldUpdate(e),t?(this.willUpdate(e),this._$EO?.forEach(s=>s.hostUpdate?.()),this.update(e)):this._$EM()}catch(s){throw t=!1,this._$EM(),s}t&&this._$AE(e)}willUpdate(t){}_$AE(t){this._$EO?.forEach(e=>e.hostUpdated?.()),this.hasUpdated||(this.hasUpdated=!0,this.firstUpdated(t)),this.updated(t)}_$EM(){this._$AL=new Map,this.isUpdatePending=!1}get updateComplete(){return this.getUpdateComplete()}getUpdateComplete(){return this._$ES}shouldUpdate(t){return!0}update(t){this._$Eq&&=this._$Eq.forEach(e=>this._$ET(e,this[e])),this._$EM()}updated(t){}firstUpdated(t){}};A.elementStyles=[],A.shadowRootOptions={mode:"open"},A[O("elementProperties")]=new Map,A[O("finalized")]=new Map,Dt?.({ReactiveElement:A}),(G.reactiveElementVersions??=[]).push("2.1.2");var ot=globalThis,vt=r=>r,X=ot.trustedTypes,bt=X?X.createPolicy("lit-html",{createHTML:r=>r}):void 0,_t="$lit$",S=`lit$${Math.random().toFixed(9).slice(2)}$`,kt="?"+S,Vt=`<${kt}>`,T=document,V=()=>T.createComment(""),W=r=>r===null||typeof r!="object"&&typeof r!="function",at=Array.isArray,Wt=r=>at(r)||typeof r?.[Symbol.iterator]=="function",tt=`[ 	
\f\r]`,D=/<(?:(!--|\/[^a-zA-Z])|(\/?[a-zA-Z][^>\s]*)|(\/?$))/g,yt=/-->/g,xt=/>/g,M=RegExp(`>|${tt}(?:([^\\s"'>=/]+)(${tt}*=${tt}*(?:[^ 	
\f\r"'\`<>=]|("|')|))|$)`,"g"),$t=/'/g,wt=/"/g,At=/^(?:script|style|textarea|title)$/i,lt=r=>(t,...e)=>({_$litType$:r,strings:t,values:e}),u=lt(1),St=lt(2),te=lt(3),R=Symbol.for("lit-noChange"),y=Symbol.for("lit-nothing"),Et=new WeakMap,P=T.createTreeWalker(T,129);function Ct(r,t){if(!at(r)||!r.hasOwnProperty("raw"))throw Error("invalid template strings array");return bt!==void 0?bt.createHTML(t):t}var qt=(r,t)=>{let e=r.length-1,s=[],i,n=t===2?"<svg>":t===3?"<math>":"",o=D;for(let h=0;h<e;h++){let a=r[h],d,p,l=-1,v=0;for(;v<a.length&&(o.lastIndex=v,p=o.exec(a),p!==null);)v=o.lastIndex,o===D?p[1]==="!--"?o=yt:p[1]!==void 0?o=xt:p[2]!==void 0?(At.test(p[2])&&(i=RegExp("</"+p[2],"g")),o=M):p[3]!==void 0&&(o=M):o===M?p[0]===">"?(o=i??D,l=-1):p[1]===void 0?l=-2:(l=o.lastIndex-p[2].length,d=p[1],o=p[3]===void 0?M:p[3]==='"'?wt:$t):o===wt||o===$t?o=M:o===yt||o===xt?o=D:(o=M,i=void 0);let g=o===M&&r[h+1].startsWith("/>")?" ":"";n+=o===D?a+Vt:l>=0?(s.push(d),a.slice(0,l)+_t+a.slice(l)+S+g):a+S+(l===-2?h:g)}return[Ct(r,n+(r[e]||"<?>")+(t===2?"</svg>":t===3?"</math>":"")),s]},q=class r{constructor({strings:t,_$litType$:e},s){let i;this.parts=[];let n=0,o=0,h=t.length-1,a=this.parts,[d,p]=qt(t,e);if(this.el=r.createElement(d,s),P.currentNode=this.el.content,e===2||e===3){let l=this.el.content.firstChild;l.replaceWith(...l.childNodes)}for(;(i=P.nextNode())!==null&&a.length<h;){if(i.nodeType===1){if(i.hasAttributes())for(let l of i.getAttributeNames())if(l.endsWith(_t)){let v=p[o++],g=i.getAttribute(l).split(S),m=/([.?@])?(.*)/.exec(v);a.push({type:1,index:n,name:m[2],strings:g,ctor:m[1]==="."?st:m[1]==="?"?it:m[1]==="@"?rt:I}),i.removeAttribute(l)}else l.startsWith(S)&&(a.push({type:6,index:n}),i.removeAttribute(l));if(At.test(i.tagName)){let l=i.textContent.split(S),v=l.length-1;if(v>0){i.textContent=X?X.emptyScript:"";for(let g=0;g<v;g++)i.append(l[g],V()),P.nextNode(),a.push({type:2,index:++n});i.append(l[v],V())}}}else if(i.nodeType===8)if(i.data===kt)a.push({type:2,index:n});else{let l=-1;for(;(l=i.data.indexOf(S,l+1))!==-1;)a.push({type:7,index:n}),l+=S.length-1}n++}}static createElement(t,e){let s=T.createElement("template");return s.innerHTML=t,s}};function N(r,t,e=r,s){if(t===R)return t;let i=s!==void 0?e._$Co?.[s]:e._$Cl,n=W(t)?void 0:t._$litDirective$;return i?.constructor!==n&&(i?._$AO?.(!1),n===void 0?i=void 0:(i=new n(r),i._$AT(r,e,s)),s!==void 0?(e._$Co??=[])[s]=i:e._$Cl=i),i!==void 0&&(t=N(r,i._$AS(r,t.values),i,s)),t}var et=class{constructor(t,e){this._$AV=[],this._$AN=void 0,this._$AD=t,this._$AM=e}get parentNode(){return this._$AM.parentNode}get _$AU(){return this._$AM._$AU}u(t){let{el:{content:e},parts:s}=this._$AD,i=(t?.creationScope??T).importNode(e,!0);P.currentNode=i;let n=P.nextNode(),o=0,h=0,a=s[0];for(;a!==void 0;){if(o===a.index){let d;a.type===2?d=new F(n,n.nextSibling,this,t):a.type===1?d=new a.ctor(n,a.name,a.strings,this,t):a.type===6&&(d=new nt(n,this,t)),this._$AV.push(d),a=s[++h]}o!==a?.index&&(n=P.nextNode(),o++)}return P.currentNode=T,i}p(t){let e=0;for(let s of this._$AV)s!==void 0&&(s.strings!==void 0?(s._$AI(t,s,e),e+=s.strings.length-2):s._$AI(t[e])),e++}},F=class r{get _$AU(){return this._$AM?._$AU??this._$Cv}constructor(t,e,s,i){this.type=2,this._$AH=y,this._$AN=void 0,this._$AA=t,this._$AB=e,this._$AM=s,this.options=i,this._$Cv=i?.isConnected??!0}get parentNode(){let t=this._$AA.parentNode,e=this._$AM;return e!==void 0&&t?.nodeType===11&&(t=e.parentNode),t}get startNode(){return this._$AA}get endNode(){return this._$AB}_$AI(t,e=this){t=N(this,t,e),W(t)?t===y||t==null||t===""?(this._$AH!==y&&this._$AR(),this._$AH=y):t!==this._$AH&&t!==R&&this._(t):t._$litType$!==void 0?this.$(t):t.nodeType!==void 0?this.T(t):Wt(t)?this.k(t):this._(t)}O(t){return this._$AA.parentNode.insertBefore(t,this._$AB)}T(t){this._$AH!==t&&(this._$AR(),this._$AH=this.O(t))}_(t){this._$AH!==y&&W(this._$AH)?this._$AA.nextSibling.data=t:this.T(T.createTextNode(t)),this._$AH=t}$(t){let{values:e,_$litType$:s}=t,i=typeof s=="number"?this._$AC(t):(s.el===void 0&&(s.el=q.createElement(Ct(s.h,s.h[0]),this.options)),s);if(this._$AH?._$AD===i)this._$AH.p(e);else{let n=new et(i,this),o=n.u(this.options);n.p(e),this.T(o),this._$AH=n}}_$AC(t){let e=Et.get(t.strings);return e===void 0&&Et.set(t.strings,e=new q(t)),e}k(t){at(this._$AH)||(this._$AH=[],this._$AR());let e=this._$AH,s,i=0;for(let n of t)i===e.length?e.push(s=new r(this.O(V()),this.O(V()),this,this.options)):s=e[i],s._$AI(n),i++;i<e.length&&(this._$AR(s&&s._$AB.nextSibling,i),e.length=i)}_$AR(t=this._$AA.nextSibling,e){for(this._$AP?.(!1,!0,e);t!==this._$AB;){let s=vt(t).nextSibling;vt(t).remove(),t=s}}setConnected(t){this._$AM===void 0&&(this._$Cv=t,this._$AP?.(t))}},I=class{get tagName(){return this.element.tagName}get _$AU(){return this._$AM._$AU}constructor(t,e,s,i,n){this.type=1,this._$AH=y,this._$AN=void 0,this.element=t,this.name=e,this._$AM=i,this.options=n,s.length>2||s[0]!==""||s[1]!==""?(this._$AH=Array(s.length-1).fill(new String),this.strings=s):this._$AH=y}_$AI(t,e=this,s,i){let n=this.strings,o=!1;if(n===void 0)t=N(this,t,e,0),o=!W(t)||t!==this._$AH&&t!==R,o&&(this._$AH=t);else{let h=t,a,d;for(t=n[0],a=0;a<n.length-1;a++)d=N(this,h[s+a],e,a),d===R&&(d=this._$AH[a]),o||=!W(d)||d!==this._$AH[a],d===y?t=y:t!==y&&(t+=(d??"")+n[a+1]),this._$AH[a]=d}o&&!i&&this.j(t)}j(t){t===y?this.element.removeAttribute(this.name):this.element.setAttribute(this.name,t??"")}},st=class extends I{constructor(){super(...arguments),this.type=3}j(t){this.element[this.name]=t===y?void 0:t}},it=class extends I{constructor(){super(...arguments),this.type=4}j(t){this.element.toggleAttribute(this.name,!!t&&t!==y)}},rt=class extends I{constructor(t,e,s,i,n){super(t,e,s,i,n),this.type=5}_$AI(t,e=this){if((t=N(this,t,e,0)??y)===R)return;let s=this._$AH,i=t===y&&s!==y||t.capture!==s.capture||t.once!==s.once||t.passive!==s.passive,n=t!==y&&(s===y||i);i&&this.element.removeEventListener(this.name,this,s),n&&this.element.addEventListener(this.name,this,t),this._$AH=t}handleEvent(t){typeof this._$AH=="function"?this._$AH.call(this.options?.host??this.element,t):this._$AH.handleEvent(t)}},nt=class{constructor(t,e,s){this.element=t,this.type=6,this._$AN=void 0,this._$AM=e,this.options=s}get _$AU(){return this._$AM._$AU}_$AI(t){N(this,t)}};var Ft=ot.litHtmlPolyfillSupport;Ft?.(q,F),(ot.litHtmlVersions??=[]).push("3.3.3");var Mt=(r,t,e)=>{let s=e?.renderBefore??t,i=s._$litPart$;if(i===void 0){let n=e?.renderBefore??null;s._$litPart$=i=new F(t.insertBefore(V(),n),n,void 0,e??{})}return i._$AI(r),i};var ht=globalThis,E=class extends A{constructor(){super(...arguments),this.renderOptions={host:this},this._$Do=void 0}createRenderRoot(){let t=super.createRenderRoot();return this.renderOptions.renderBefore??=t.firstChild,t}update(t){let e=this.render();this.hasUpdated||(this.renderOptions.isConnected=this.isConnected),super.update(t),this._$Do=Mt(e,this.renderRoot,this.renderOptions)}connectedCallback(){super.connectedCallback(),this._$Do?.setConnected(!0)}disconnectedCallback(){super.disconnectedCallback(),this._$Do?.setConnected(!1)}render(){return R}};E._$litElement$=!0,E.finalized=!0,ht.litElementHydrateSupport?.({LitElement:E});var Bt=ht.litElementPolyfillSupport;Bt?.({LitElement:E});(ht.litElementVersions??=[]).push("4.2.2");var U=r=>(t,e)=>{e!==void 0?e.addInitializer(()=>{customElements.define(r,t)}):customElements.define(r,t)};var Kt={attribute:!0,type:String,converter:j,reflect:!1,hasChanged:Q},Gt=(r=Kt,t,e)=>{let{kind:s,metadata:i}=e,n=globalThis.litPropertyMetadata.get(i);if(n===void 0&&globalThis.litPropertyMetadata.set(i,n=new Map),s==="setter"&&((r=Object.create(r)).wrapped=!0),n.set(e.name,r),s==="accessor"){let{name:o}=e;return{set(h){let a=t.get.call(this);t.set.call(this,h),this.requestUpdate(o,a,r,!0,h)},init(h){return h!==void 0&&this.C(o,void 0,r,h),h}}}if(s==="setter"){let{name:o}=e;return function(h){let a=this[o];t.call(this,h),this.requestUpdate(o,a,r,!0,h)}}throw Error("Unsupported decorator location: "+s)};function f(r){return(t,e)=>typeof e=="object"?Gt(r,t,e):((s,i,n)=>{let o=i.hasOwnProperty(n);return i.constructor.createProperty(n,s),o?Object.getOwnPropertyDescriptor(i,n):void 0})(r,t,e)}function x(r){return f({...r,state:!0,attribute:!1})}var H=(r,t,e)=>(e.configurable=!0,e.enumerable=!0,Reflect.decorate&&typeof t!="object"&&Object.defineProperty(r,t,e),e);function ct(r,t){return(e,s,i)=>{let n=o=>o.renderRoot?.querySelector(r)??null;if(t){let{get:o,set:h}=typeof s=="object"?e:i??(()=>{let a=Symbol();return{get(){return this[a]},set(d){this[a]=d}}})();return H(e,s,{get(){let a=o.call(this);return a===void 0&&(a=n(this),(a!==null||this.hasUpdated)&&h.call(this,a)),a}})}return H(e,s,{get(){return n(this)}})}}var Pt={signature:{w:24,h:24,d:"M2 19h20v2H2v-2zm2.5-3.2c1.2-2.4 2.5-6.8 3.6-6.8 1.2 0 .3 5.2 1.6 5.2 1 0 2.1-2.5 3.1-2.5.9 0 1.2 1.6 2.1 1.6 1.1 0 2.1-1.3 3.1-1.3h2.5v2H18c-.8 0-1.6 1.3-3.1 1.3-1.2 0-1.9-.9-2.3-1.5-.8 1-1.8 2.4-3.1 2.4-1.6 0-2-2.2-1.9-3.9-.6 1.4-1.2 2.9-1.7 4l-1.4-.5z"},barcode:{w:24,h:24,d:"M2 5h2v14H2V5zm3 0h1v14H5V5zm2 0h2v14H7V5zm3 0h1v14h-1V5zm2 0h3v14h-3V5zm4 0h1v14h-1V5zm2 0h1v14h-1V5zm2 0h2v14h-2V5z"},xmark:{w:24,h:24,d:"M18.3 5.7a1 1 0 0 0-1.4 0L12 10.6 7.1 5.7a1 1 0 1 0-1.4 1.4l4.9 4.9-4.9 4.9a1 1 0 1 0 1.4 1.4l4.9-4.9 4.9 4.9a1 1 0 0 0 1.4-1.4L13.4 12l4.9-4.9a1 1 0 0 0 0-1.4z"},warning:{w:24,h:24,d:"M12 2 1 21h22L12 2zm0 4.8L19.5 19h-15L12 6.8zM11 10v5h2v-5h-2zm0 6v2h2v-2h-2z"},circleCheck:{w:24,h:24,d:"M12 2a10 10 0 1 0 0 20 10 10 0 0 0 0-20zm-1.2 14.2-4-4 1.4-1.4 2.6 2.6 5.6-5.6 1.4 1.4-7 7z"},circleXmark:{w:24,h:24,d:"M12 2a10 10 0 1 0 0 20 10 10 0 0 0 0-20zm4.2 12.8-1.4 1.4L12 13.4l-2.8 2.8-1.4-1.4L10.6 12 7.8 9.2l1.4-1.4L12 10.6l2.8-2.8 1.4 1.4L13.4 12l2.8 2.8z"}};function C(r,t){let e=Pt[r],s=["display:inline-block",`width:${t?.size??"1em"}`,`height:${t?.size??"1em"}`,"vertical-align:-0.14em","flex-shrink:0"];return t?.color&&s.push(`color:${t.color}`),t?.marginRight&&s.push(`margin-right:${t.marginRight}`),u`<svg
    aria-hidden="true"
    focusable="false"
    viewBox="0 0 ${e.w} ${e.h}"
    style=${s.join(";")}
  >
    ${St`<path fill="currentColor" d=${e.d}></path>`}
  </svg>`}function dt(r,t){let e=Pt[r],s=t?`color:${t};`:"";return`<svg aria-hidden="true" focusable="false" viewBox="0 0 ${e.w} ${e.h}" style="display:inline-block;width:1em;height:1em;vertical-align:-0.14em;flex-shrink:0;${s}"><path fill="currentColor" d="${e.d}"></path></svg>`}var J="http://www.w3.org/2000/svg",$=class extends E{constructor(){super(...arguments);this.label="Signatur";this.value="";this.disabled=!1;this.height=160;this.hasStroke=!1;this.existingPreviewUrl="";this.isDrawing=!1;this.activePointerId=null;this.svgWidth=340;this.svgHeight=160;this.cachedRect=null;this.lastPoint=null;this.lastMidPoint=null;this.lastWidth=3.2;this.lastEmittedValue="";this.onResize=()=>{this.hasStroke||this.syncSvgSize()}}connectedCallback(){super.connectedCallback(),window.addEventListener("resize",this.onResize)}disconnectedCallback(){super.disconnectedCallback(),window.removeEventListener("resize",this.onResize)}firstUpdated(){this.syncSvgSize(),this.applyExternalValue(this.value)}updated(e){e.has("height")&&!this.hasStroke&&this.syncSvgSize(),e.has("value")&&this.value!==this.lastEmittedValue&&!this.isDrawing&&this.applyExternalValue(this.value)}applyExternalValue(e){let s=String(e??"").trim();if(this.pathsGroup&&(this.pathsGroup.innerHTML=""),!s){this.existingPreviewUrl="",this.hasStroke=!1,this.lastEmittedValue="";return}s.startsWith("data:image/")?(this.existingPreviewUrl=s,this.hasStroke=!0):s.startsWith("<svg")?(this.existingPreviewUrl=`data:image/svg+xml;utf8,${encodeURIComponent(s)}`,this.hasStroke=!0):(this.existingPreviewUrl="",this.hasStroke=!1)}syncSvgSize(){if(!this.svgEl)return;let e=this.svgEl.getBoundingClientRect();this.svgWidth=Math.round(e.width)||340,this.svgHeight=Math.round(e.height)||this.height||160,this.svgEl.setAttribute("viewBox",`0 0 ${this.svgWidth} ${this.svgHeight}`)}getCoordinates(e){let s=this.cachedRect??this.svgEl.getBoundingClientRect(),i=s.width>0?this.svgWidth/s.width:1,n=s.height>0?this.svgHeight/s.height:1;return{x:(e.clientX-s.left)*i,y:(e.clientY-s.top)*n}}handlePointerDown(e){if(this.disabled||!this.svgEl||!this.pathsGroup||e.pointerType==="mouse"&&e.button!==0)return;e.preventDefault(),this.existingPreviewUrl&&(this.existingPreviewUrl="",this.pathsGroup.innerHTML=""),this.pathsGroup.childNodes.length===0&&this.syncSvgSize(),this.cachedRect=this.svgEl.getBoundingClientRect(),this.isDrawing=!0,this.activePointerId=e.pointerId;try{this.svgEl.setPointerCapture(e.pointerId)}catch{}let s=this.getCoordinates(e),i=performance.now();this.lastPoint={...s,time:i},this.lastMidPoint={...s},this.lastWidth=3.2;let n=document.createElementNS(J,"circle");n.setAttribute("cx",s.x.toFixed(1)),n.setAttribute("cy",s.y.toFixed(1)),n.setAttribute("r",(this.lastWidth/2).toFixed(1)),n.setAttribute("fill","#0f172a"),this.pathsGroup.appendChild(n),this.hasStroke||(this.hasStroke=!0)}handlePointerMove(e){if(!this.isDrawing||this.disabled||!this.lastPoint||!this.lastMidPoint||this.activePointerId!==null&&e.pointerId!==this.activePointerId)return;e.preventDefault();let s=performance.now(),i={...this.getCoordinates(e),time:s},n=i.x-this.lastPoint.x,o=i.y-this.lastPoint.y,h=Math.hypot(n,o);if(h<2)return;let a=Math.max(1,s-this.lastPoint.time),d=h/a,v=Math.max(2.8,8/(1+d*.75)),g=this.lastWidth*.8+v*.2,m={x:(this.lastPoint.x+i.x)/2,y:(this.lastPoint.y+i.y)/2},_=(this.lastWidth+g)/2,k=document.createElementNS(J,"path");k.setAttribute("fill","none"),k.setAttribute("stroke","#0f172a"),k.setAttribute("stroke-linecap","round"),k.setAttribute("stroke-linejoin","round"),k.setAttribute("stroke-width",_.toFixed(2)),k.setAttribute("d",`M ${this.lastMidPoint.x.toFixed(1)} ${this.lastMidPoint.y.toFixed(1)} Q ${this.lastPoint.x.toFixed(1)} ${this.lastPoint.y.toFixed(1)} ${m.x.toFixed(1)} ${m.y.toFixed(1)}`),this.pathsGroup.appendChild(k),this.lastPoint=i,this.lastMidPoint=m,this.lastWidth=g,this.hasStroke||(this.hasStroke=!0)}handlePointerUp(e){if(this.isDrawing&&!(this.activePointerId!==null&&e.pointerId!==this.activePointerId)){this.isDrawing=!1,this.activePointerId=null,this.cachedRect=null;try{this.svgEl.releasePointerCapture(e.pointerId)}catch{}if(this.lastMidPoint&&this.lastPoint&&this.pathsGroup){let s=document.createElementNS(J,"path");s.setAttribute("fill","none"),s.setAttribute("stroke","#0f172a"),s.setAttribute("stroke-linecap","round"),s.setAttribute("stroke-linejoin","round"),s.setAttribute("stroke-width",this.lastWidth.toFixed(2)),s.setAttribute("d",`M ${this.lastMidPoint.x.toFixed(1)} ${this.lastMidPoint.y.toFixed(1)} L ${this.lastPoint.x.toFixed(1)} ${this.lastPoint.y.toFixed(1)}`),this.pathsGroup.appendChild(s)}this.emitSignature()}}buildSvgExport(){if(!this.pathsGroup||this.pathsGroup.childNodes.length===0)return null;let e=`<svg xmlns="${J}" viewBox="0 0 ${this.svgWidth} ${this.svgHeight}" width="${this.svgWidth}" height="${this.svgHeight}">${this.pathsGroup.innerHTML}</svg>`;return{dataUrl:`data:image/svg+xml;utf8,${encodeURIComponent(e)}`,rawSvg:e}}emitSignature(){let e=this.buildSvgExport();e&&(this.lastEmittedValue=e.dataUrl,this.value=e.dataUrl,this.dispatchEvent(new CustomEvent("signature-change",{detail:{dataUrl:e.dataUrl,rawSvg:e.rawSvg},bubbles:!0,composed:!0})))}save(){let e=this.buildSvgExport();e&&(this.lastEmittedValue=e.dataUrl,this.value=e.dataUrl,this.dispatchEvent(new CustomEvent("signature-saved",{detail:{image:e.dataUrl,rawSvg:e.rawSvg,category:"signatures"},bubbles:!0,composed:!0})))}clear(){this.pathsGroup&&(this.pathsGroup.innerHTML=""),this.existingPreviewUrl="",this.hasStroke=!1,this.lastPoint=null,this.lastMidPoint=null,this.lastEmittedValue="",this.value="",this.dispatchEvent(new CustomEvent("signature-change",{detail:{dataUrl:"",rawSvg:""},bubbles:!0,composed:!0})),this.dispatchEvent(new CustomEvent("signature-cleared",{bubbles:!0,composed:!0}))}render(){return u`
      <div class="top-row">
        <label>${C("signature")} ${this.label}</label>
        ${this.hasStroke&&!this.disabled?u`<button type="button" class="clear-btn" @click=${this.clear}>Rensa</button>`:""}
      </div>
      <div class="pad-wrap ${this.hasStroke?"signed":""}">
        <svg
          id="sig-svg"
          class="sig-canvas"
          style="height:${this.height}px;"
          @pointerdown=${this.handlePointerDown}
          @pointermove=${this.handlePointerMove}
          @pointerup=${this.handlePointerUp}
          @pointercancel=${this.handlePointerUp}
        >
          <g id="paths-group"></g>
        </svg>
        ${this.existingPreviewUrl?u`<img class="existing-preview" src=${this.existingPreviewUrl} alt="Sparad signatur" />`:""}
        <div class="baseline"></div>
        ${this.hasStroke?"":u`<div class="placeholder">Skriv din signatur här med fingret</div>`}
      </div>
    `}};$.styles=L`
    :host {
      display: block;
      font-family: system-ui, -apple-system, sans-serif;
    }

    .top-row {
      display: flex;
      justify-content: space-between;
      align-items: center;
      margin-bottom: 6px;
      gap: 8px;
    }

    label {
      font-size: 0.82rem;
      font-weight: 700;
      color: var(--text-primary, #334155);
      display: inline-flex;
      align-items: center;
      gap: 6px;
    }

    .clear-btn {
      background: var(--bg-subtle, #f1f5f9);
      color: var(--text-secondary, #475569);
      border: 1px solid var(--border-color, #cbd5e1);
      border-radius: 8px;
      padding: 4px 10px;
      font-size: 0.78rem;
      font-weight: 700;
      cursor: pointer;
      font-family: inherit;
    }

    .clear-btn:hover {
      border-color: var(--brand-primary, #0284c7);
    }

    .clear-btn:active {
      opacity: 0.85;
    }

    .pad-wrap {
      position: relative;
      border: 2px dashed var(--sub-border-dashed, #94a3b8);
      border-radius: 12px;
      background: var(--sub-surface, #ffffff);
      overflow: hidden;
      touch-action: none;
    }

    .pad-wrap.signed {
      border-style: solid;
      border-color: var(--sub-valid-border, #16a34a);
      background: var(--sub-surface, #ffffff);
    }

    svg.sig-canvas {
      display: block;
      width: 100%;
      cursor: crosshair;
      touch-action: none;
      user-select: none;
      -webkit-user-select: none;
      filter: var(--sub-sig-filter, none);
    }

    .existing-preview {
      position: absolute;
      inset: 0;
      width: 100%;
      height: 100%;
      object-fit: contain;
      pointer-events: none;
      filter: var(--sub-sig-filter, none);
    }

    .placeholder {
      position: absolute;
      inset: 0;
      display: flex;
      align-items: center;
      justify-content: center;
      pointer-events: none;
      color: var(--sub-muted, #94a3b8);
      font-size: 0.88rem;
      font-weight: 600;
    }

    .baseline {
      position: absolute;
      left: 16px;
      right: 16px;
      bottom: 24px;
      height: 1px;
      background: var(--sub-divider, #e2e8f0);
      pointer-events: none;
    }
  `,c([f({type:String})],$.prototype,"label",2),c([f({type:String})],$.prototype,"value",2),c([f({type:Boolean})],$.prototype,"disabled",2),c([f({type:Number})],$.prototype,"height",2),c([ct("#sig-svg")],$.prototype,"svgEl",2),c([ct("#paths-group")],$.prototype,"pathsGroup",2),c([x()],$.prototype,"hasStroke",2),c([x()],$.prototype,"existingPreviewUrl",2),$=c([U("sub-signature-pad")],$);var w=class extends E{constructor(){super(...arguments);this.label="Streckkod / EAN";this.value="";this.placeholder="Skanna eller skriv kod...";this.expected="";this.allowOverride=!1;this.disabled=!1;this.scanning=!1;this.scanError="";this.scanner=null;this.overlayEl=null}disconnectedCallback(){super.disconnectedCallback(),this.stopScanner()}get isValid(){let e=this.expected.trim();if(!e)return!0;let s=this.value.trim();return s?!!(s===e||this.allowOverride&&s==="0000"):!1}emitChange(e,s="input"){this.value=e,this.dispatchEvent(new CustomEvent("value-change",{detail:{value:e,valid:this.isValid,source:s},bubbles:!0,composed:!0}))}async startScanner(){if(this.disabled||this.scanning)return;this.scanError="",this.scanning=!0;let e=`sub-qr-reader-${Date.now()}-${Math.random().toString(36).slice(2,6)}`,s=document.createElement("div");s.style.cssText=["position:fixed","inset:0","z-index:99999","background:#020617","display:flex","flex-direction:column","color:#fff","font-family:system-ui,-apple-system,sans-serif","padding:env(safe-area-inset-top) 0 env(safe-area-inset-bottom)"].join(";");let i=document.createElement("div");i.style.cssText="display:flex;align-items:center;justify-content:space-between;padding:14px 16px;background:#0f172a;border-bottom:1px solid #1e293b;";let n=document.createElement("div"),o=document.createElement("div");o.style.cssText="font-weight:800;font-size:1rem;display:flex;align-items:center;gap:8px;",o.innerHTML=dt("barcode");let h=document.createElement("span");h.textContent=this.label,o.appendChild(h);let a=document.createElement("div");if(a.style.cssText="font-size:0.8rem;color:#94a3b8;margin-top:2px;",this.expected){a.append("F\xF6rv\xE4ntad kod: ");let g=document.createElement("strong");g.style.cssText="color:#facc15;font-family:monospace;",g.textContent=this.expected,a.appendChild(g)}else a.textContent="Rikta kameran mot streckkoden";n.append(o,a),i.appendChild(n);let d=document.createElement("button");d.type="button",d.innerHTML=`${dt("xmark")} St\xE4ng`,d.style.cssText="background:#dc2626;color:#fff;border:none;border-radius:10px;padding:10px 16px;font-weight:700;font-size:0.95rem;cursor:pointer;display:inline-flex;align-items:center;gap:6px;",d.onclick=()=>void this.stopScanner(),i.appendChild(d);let p=document.createElement("div");p.style.cssText="flex:1;display:flex;flex-direction:column;align-items:center;justify-content:center;padding:16px;overflow:hidden;";let l=document.createElement("div");l.id=e,l.style.cssText="width:100%;max-width:440px;border-radius:14px;overflow:hidden;background:#000;",p.appendChild(l);let v=document.createElement("div");v.textContent="H\xE5ll telefonen 10\u201320 cm fr\xE5n burkens streckkod",v.style.cssText="margin-top:14px;font-size:0.85rem;color:#cbd5e1;text-align:center;",p.appendChild(v),s.appendChild(i),s.appendChild(p),document.body.appendChild(s),this.overlayEl=s;try{let{Html5Qrcode:g,Html5QrcodeSupportedFormats:m}=await import("./esm-UN66Z65M.js"),_=new g(e,{formatsToSupport:[m.EAN_13,m.EAN_8,m.CODE_128,m.CODE_39,m.UPC_A,m.UPC_E,m.QR_CODE,m.DATA_MATRIX],verbose:!1});this.scanner=_,await _.start({facingMode:"environment"},{fps:12,qrbox:{width:280,height:140},aspectRatio:1.333},k=>{let Ht=k.trim();if(typeof navigator<"u"&&"vibrate"in navigator)try{navigator.vibrate(80)}catch{}this.emitChange(Ht,"scan"),this.stopScanner()},()=>{})}catch(g){console.error("Kameraskanning misslyckades:",g);let m=g;this.scanError=m?.message?.includes("Permission")||m?.name==="NotAllowedError"?"Kamerabeh\xF6righet nekad. Till\xE5t kamera i webbl\xE4saren eller skriv in koden manuellt.":"Kunde inte starta kameran p\xE5 denna enhet. Skriv in koden manuellt.",await this.stopScanner()}}async stopScanner(){let e=this.scanner;if(this.scanner=null,e)try{e.isScanning&&await e.stop(),e.clear()}catch{}this.overlayEl&&(this.overlayEl.remove(),this.overlayEl=null),this.scanning=!1}render(){let e=!!this.expected.trim(),s=!!this.value.trim(),i=this.isValid,n=e&&s?i?"valid":"invalid":"";return u`
      <div class="label-row">
        <label>${this.label}</label>
        ${e?u`<span class="expected-chip">Ska vara: ${this.expected}</span>`:""}
      </div>

      <div class="input-row">
        <input
          type="text"
          inputmode="text"
          class=${n}
          placeholder=${this.placeholder}
          ?disabled=${this.disabled}
          .value=${this.value}
          @input=${o=>this.emitChange(o.target.value,"input")}
        />
        <button
          type="button"
          class="scan-btn"
          ?disabled=${this.disabled||this.scanning}
          @click=${this.startScanner}
        >
          ${C("barcode")} Skanna
        </button>
      </div>

      ${this.scanError?u`<div class="status-row err-msg">${C("warning")} ${this.scanError}</div>`:""}

      ${e?u`
            <div class="status-row">
              <div>
                ${s?this.value.trim()==="0000"&&this.allowOverride?u`<span class="warn-msg">${C("warning")} Override aktiv (0000 – streckkod saknas)</span>`:i?u`<span class="ok-msg">${C("circleCheck")} GTIN stämmer!</span>`:u`<span class="err-msg">${C("circleXmark")} GTIN stämmer inte! Ska vara: ${this.expected}</span>`:u`<span class="hint-msg">Skanna burkens EAN-kod för att verifiera sorten</span>`}
              </div>
              ${this.allowOverride&&!i?u`
                    <button
                      type="button"
                      class="override-btn"
                      ?disabled=${this.disabled}
                      @click=${()=>this.emitChange("0000","input")}
                    >
                      0000 (Kod saknas)
                    </button>
                  `:""}
            </div>
          `:""}
    `}};w.styles=L`
    :host {
      display: block;
      font-family: system-ui, -apple-system, sans-serif;
    }

    .label-row {
      display: flex;
      justify-content: space-between;
      align-items: center;
      margin-bottom: 6px;
      gap: 8px;
    }

    label {
      font-size: 0.82rem;
      font-weight: 700;
      color: var(--text-primary, #334155);
    }

    .expected-chip {
      font-size: 0.72rem;
      font-weight: 700;
      padding: 2px 8px;
      border-radius: 999px;
      background: var(--sub-chip-bg, #e2e8f0);
      color: var(--text-primary, #334155);
      font-family: ui-monospace, monospace;
    }

    .input-row {
      display: flex;
      gap: 8px;
      align-items: stretch;
    }

    input {
      flex: 1;
      min-width: 0;
      padding: 12px 14px;
      border-radius: 10px;
      border: 2px solid var(--border-color, #cbd5e1);
      font-size: 1rem;
      font-weight: 600;
      font-family: ui-monospace, monospace;
      background: var(--sub-input-bg, #fff);
      color: var(--sub-input-text, #0f172a);
      box-sizing: border-box;
    }

    input::placeholder {
      color: var(--sub-muted, #64748b);
    }

    input:focus {
      outline: none;
      border-color: var(--brand-primary, #2563eb);
      box-shadow: 0 0 0 3px rgba(37, 99, 235, 0.2);
    }

    input.valid {
      border-color: var(--sub-valid-border, #16a34a);
      background: var(--sub-valid-bg, #f0fdf4);
    }

    input.invalid {
      border-color: var(--sub-invalid-border, #dc2626);
      background: var(--sub-invalid-bg, #fef2f2);
    }

    .scan-btn {
      display: inline-flex;
      align-items: center;
      justify-content: center;
      gap: 6px;
      padding: 0 16px;
      min-height: 48px;
      border-radius: 10px;
      border: none;
      background: var(--sub-btn-bg, #0f172a);
      color: var(--sub-btn-text, #fff);
      font-size: 0.92rem;
      font-weight: 700;
      cursor: pointer;
      white-space: nowrap;
      flex-shrink: 0;
    }

    .scan-btn:active {
      transform: scale(0.98);
    }

    .scan-btn:disabled {
      opacity: 0.55;
      cursor: not-allowed;
    }

    .status-row {
      margin-top: 6px;
      display: flex;
      flex-wrap: wrap;
      align-items: center;
      justify-content: space-between;
      gap: 8px;
      font-size: 0.8rem;
      font-weight: 600;
    }

    .hint-msg {
      color: var(--sub-muted, #64748b);
    }

    .warn-msg {
      color: var(--sub-warn-text, #b45309);
    }

    .ok-msg {
      color: var(--sub-ok-text, #15803d);
    }

    .err-msg {
      color: var(--sub-err-text, #b91c1c);
    }

    .override-btn {
      background: var(--sub-warn-bg, #fef3c7);
      color: var(--sub-warn-text, #92400e);
      border: 1px solid var(--sub-warn-border, #fcd34d);
      border-radius: 8px;
      padding: 6px 10px;
      font-size: 0.78rem;
      font-weight: 700;
      cursor: pointer;
    }
  `,c([f({type:String})],w.prototype,"label",2),c([f({type:String})],w.prototype,"value",2),c([f({type:String})],w.prototype,"placeholder",2),c([f({type:String})],w.prototype,"expected",2),c([f({type:Boolean})],w.prototype,"allowOverride",2),c([f({type:Boolean})],w.prototype,"disabled",2),c([x()],w.prototype,"scanning",2),c([x()],w.prototype,"scanError",2),w=c([U("sub-barcode-scanner")],w);var Tt=1400,Qt=.82,Rt={fromAttribute(r){if(r===null)return!1;let t=r.trim().toLowerCase();return t===""||t==="true"||t==="1"||t==="yes"}},b=class extends E{constructor(){super(...arguments);this.name="";this.value="";this.placeholder="";this.extractType="";this.saveImage=!1;this.batchId="";this.compareExpected="";this.endpoint="/api/extract";this.required=!1;this.loading=!1;this.errorMsg="";this.statusMsg="";this.imageId="";this.productName="";this.matchStatus="";this.matchNote=""}createRenderRoot(){return this}get textInputEl(){return this.querySelector("input[data-gemini-text]")}get fileInputEl(){return this.querySelector("input[data-gemini-file]")}onTextInput(e){let s=e.target;this.value=s.value,this.errorMsg&&(this.errorMsg="")}triggerCamera(){if(this.loading)return;let e=this.fileInputEl;e&&(e.value="",e.click())}async compressImage(e){let s,i,n,o=null;if(typeof createImageBitmap=="function")try{let h=await createImageBitmap(e);s=h,i=h.width,n=h.height}catch{let h=await this.loadViaImgElement(e);s=h.img,i=h.width,n=h.height,o=h.url}else{let h=await this.loadViaImgElement(e);s=h.img,i=h.width,n=h.height,o=h.url}try{let h=Math.max(i,n),a=h>Tt?Tt/h:1;if(a===1&&e.type==="image/jpeg"&&e.size<=600*1024)return e;let d=Math.max(1,Math.round(i*a)),p=Math.max(1,Math.round(n*a)),l=document.createElement("canvas");l.width=d,l.height=p;let v=l.getContext("2d");if(!v)return l.width=0,l.height=0,e;v.drawImage(s,0,0,d,p);let g=await new Promise(m=>l.toBlob(_=>m(_),"image/jpeg",Qt));return l.width=0,l.height=0,g??e}finally{"close"in s&&typeof s.close=="function"&&s.close(),o&&URL.revokeObjectURL(o)}}loadViaImgElement(e){return new Promise((s,i)=>{let n=URL.createObjectURL(e),o=new Image;o.onload=()=>{s({img:o,width:o.naturalWidth||o.width,height:o.naturalHeight||o.height,url:n})},o.onerror=()=>{URL.revokeObjectURL(n),i(new Error("Kunde inte l\xE4sa vald bild."))},o.src=n})}async onFileSelected(e){let s=e.target,i=s.files&&s.files[0];if(i){if(!this.extractType.trim()){this.errorMsg="Saknar extract-type p\xE5 f\xE4ltet.";return}this.loading=!0,this.errorMsg="",this.statusMsg="",this.productName="",this.matchStatus="",this.matchNote="";try{let n=await this.compressImage(i),o=new FormData;o.append("photo",n,"capture.jpg"),o.append("extract_type",this.extractType.trim()),this.saveImage&&o.append("save_image","true"),this.batchId.trim()&&o.append("batch_id",this.batchId.trim()),this.compareExpected.trim()&&o.append("compare_expected",this.compareExpected.trim());let h=this.endpoint.trim()||"/api/extract",a=typeof AbortController=="function"?new AbortController:null,d=a?window.setTimeout(()=>a.abort(),25e3):null,p;try{p=await fetch(h,{method:"POST",body:o,credentials:"same-origin",signal:a?a.signal:void 0})}finally{d!==null&&window.clearTimeout(d)}let l={};try{l=await p.json()}catch{}if(!p.ok){this.errorMsg=l.error||(p.status===503?"Gemini API \xE4r inte konfigurerad.":"Kunde inte l\xE4sa av bilden. F\xF6rs\xF6k igen eller skriv in manuellt.");return}typeof l.image_id=="number"&&l.image_id>0&&(this.imageId=String(l.image_id)),typeof l.product_name=="string"&&l.product_name.trim()&&(this.productName=l.product_name.trim());let v=typeof l.match_status=="string"?l.match_status.trim().toLowerCase():"";(v==="match"||v==="mismatch"||v==="uncertain")&&(this.matchStatus=v),typeof l.match_note=="string"&&l.match_note.trim()&&(this.matchNote=l.match_note.trim());let g=typeof l.value=="string"?l.value.trim():"";if(!g){this.errorMsg=l.notes&&l.notes.trim()||"Ingen kod kunde l\xE4sas av fr\xE5n bilden. Skriv in manuellt eller ta en ny bild.";return}this.value=g,await this.updateComplete;let m=this.textInputEl;m&&(m.value=g,m.dispatchEvent(new Event("input",{bubbles:!0})),m.dispatchEvent(new Event("change",{bubbles:!0})));let _=[];l.confidence==="low"&&_.push("Os\xE4ker avl\xE4sning \u2014 kontrollera koden"),l.notes&&l.notes.trim()&&_.push(l.notes.trim()),this.imageId&&_.push(`Foto arkiverat (#${this.imageId})`),this.statusMsg=_.join(" \xB7 ")}catch{this.errorMsg="N\xE4tverksfel vid bildl\xE4sning. Skriv in koden manuellt eller f\xF6rs\xF6k igen."}finally{this.loading=!1,s.value=""}}}renderMatchBadge(){if(!this.matchStatus)return null;let e=this.matchNote||this.productName;return this.matchStatus==="match"?u`
        <div
          data-match-status="match"
          class="flex items-start gap-1.5 rounded-md border border-emerald-200 dark:border-emerald-800/80 bg-emerald-50 dark:bg-emerald-950/50 px-2 py-1 text-[11px] text-emerald-800 dark:text-emerald-200"
        >
          <span class="inline-flex items-center gap-1 font-bold shrink-0">
            <svg class="w-3.5 h-3.5 shrink-0" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
              <polyline points="20 6 9 17 4 12"></polyline>
            </svg>
            Rätt produkt
          </span>
          ${e?u`<span class="min-w-0 break-words">${e}</span>`:null}
        </div>
      `:this.matchStatus==="mismatch"?u`
        <div
          role="alert"
          data-match-status="mismatch"
          class="flex items-start gap-1.5 rounded-md border border-red-300 dark:border-red-800 bg-red-50 dark:bg-red-950/60 px-2 py-1 text-[11px] text-red-800 dark:text-red-200"
        >
          <span class="inline-flex items-center gap-1 font-bold shrink-0">
            <svg class="w-3.5 h-3.5 shrink-0" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
              <line x1="18" y1="6" x2="6" y2="18"></line>
              <line x1="6" y1="6" x2="18" y2="18"></line>
            </svg>
            Fel produkt!
          </span>
          ${e?u`<span class="min-w-0 break-words">${e}</span>`:null}
        </div>
      `:u`
      <div
        role="status"
        data-match-status="uncertain"
        class="flex items-start gap-1.5 rounded-md border border-amber-300 dark:border-amber-800 bg-amber-50 dark:bg-amber-950/50 px-2 py-1 text-[11px] text-amber-900 dark:text-amber-200"
      >
        <span class="inline-flex items-center gap-1 font-bold shrink-0">
          <svg class="w-3.5 h-3.5 shrink-0" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
            <path d="M10.29 3.86L1.82 18a2 2 0 0 0 1.71 3h16.94a2 2 0 0 0 1.71-3L13.71 3.86a2 2 0 0 0-3.42 0z"></path>
            <line x1="12" y1="9" x2="12" y2="13"></line>
            <line x1="12" y1="17" x2="12.01" y2="17"></line>
          </svg>
          Kontrollera produkt
        </span>
        ${e?u`<span class="min-w-0 break-words">${e}</span>`:null}
      </div>
    `}render(){let e=this.name?`${this.name}_image_id`:"";return u`
      <div class="w-full space-y-1">
        <div class="flex items-stretch gap-1.5">
          <input
            data-gemini-text
            type="text"
            name=${this.name}
            .value=${this.value}
            placeholder=${this.placeholder}
            ?required=${this.required}
            @input=${this.onTextInput}
            class="flex-1 min-w-0 rounded-lg border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-950 text-slate-900 dark:text-slate-100 px-3 py-2 text-sm font-mono shadow-sm focus:border-teal-600 dark:focus:border-teal-400 focus:outline-none"
          />
          <button
            type="button"
            ?disabled=${this.loading}
            @click=${this.triggerCamera}
            title="Fota etikett och läs av med Gemini"
            aria-label="Fota etikett och läs av med Gemini"
            class="shrink-0 inline-flex items-center justify-center gap-1.5 min-w-[42px] min-h-[38px] rounded-lg border border-teal-600/30 dark:border-teal-500/40 bg-teal-600 hover:bg-teal-700 active:bg-teal-800 disabled:opacity-60 px-2.5 text-white shadow-sm transition"
          >
            ${this.loading?u`
                  <svg class="w-4 h-4 animate-spin" viewBox="0 0 24 24" fill="none" aria-hidden="true">
                    <circle class="opacity-25" cx="12" cy="12" r="10" stroke="currentColor" stroke-width="3"></circle>
                    <path class="opacity-75" fill="currentColor" d="M4 12a8 8 0 018-8v3a5 5 0 00-5 5H4z"></path>
                  </svg>
                `:u`
                  <svg class="w-4 h-4" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
                    <path d="M23 19a2 2 0 0 1-2 2H3a2 2 0 0 1-2-2V8a2 2 0 0 1 2-2h4l2-3h6l2 3h4a2 2 0 0 1 2 2z"></path>
                    <circle cx="12" cy="13" r="4"></circle>
                  </svg>
                `}
          </button>
          <input
            data-gemini-file
            type="file"
            accept="image/*"
            capture="environment"
            class="sr-only"
            @change=${this.onFileSelected}
          />
        </div>
        ${e?u`<input type="hidden" name=${e} .value=${this.imageId} />`:null}
        ${this.renderMatchBadge()}
        ${this.errorMsg?u`<p role="alert" class="text-xs font-medium text-red-600 dark:text-red-400">${this.errorMsg}</p>`:null}
        ${!this.errorMsg&&this.statusMsg?u`<p class="text-[11px] text-teal-700 dark:text-teal-400">${this.statusMsg}</p>`:null}
      </div>
    `}};c([f({type:String})],b.prototype,"name",2),c([f({type:String})],b.prototype,"value",2),c([f({type:String})],b.prototype,"placeholder",2),c([f({type:String,attribute:"extract-type"})],b.prototype,"extractType",2),c([f({converter:Rt,attribute:"save-image"})],b.prototype,"saveImage",2),c([f({type:String,attribute:"batch-id"})],b.prototype,"batchId",2),c([f({type:String,attribute:"compare-expected"})],b.prototype,"compareExpected",2),c([f({type:String})],b.prototype,"endpoint",2),c([f({converter:Rt})],b.prototype,"required",2),c([x()],b.prototype,"loading",2),c([x()],b.prototype,"errorMsg",2),c([x()],b.prototype,"statusMsg",2),c([x()],b.prototype,"imageId",2),c([x()],b.prototype,"productName",2),c([x()],b.prototype,"matchStatus",2),c([x()],b.prototype,"matchNote",2),b=c([U("ui-gemini-input")],b);
/*! Bundled license information:

@lit/reactive-element/css-tag.js:
  (**
   * @license
   * Copyright 2019 Google LLC
   * SPDX-License-Identifier: BSD-3-Clause
   *)

@lit/reactive-element/reactive-element.js:
lit-html/lit-html.js:
lit-element/lit-element.js:
@lit/reactive-element/decorators/custom-element.js:
@lit/reactive-element/decorators/property.js:
@lit/reactive-element/decorators/state.js:
@lit/reactive-element/decorators/event-options.js:
@lit/reactive-element/decorators/base.js:
@lit/reactive-element/decorators/query.js:
@lit/reactive-element/decorators/query-all.js:
@lit/reactive-element/decorators/query-async.js:
@lit/reactive-element/decorators/query-assigned-nodes.js:
  (**
   * @license
   * Copyright 2017 Google LLC
   * SPDX-License-Identifier: BSD-3-Clause
   *)

lit-html/is-server.js:
  (**
   * @license
   * Copyright 2022 Google LLC
   * SPDX-License-Identifier: BSD-3-Clause
   *)

@lit/reactive-element/decorators/query-assigned-elements.js:
  (**
   * @license
   * Copyright 2021 Google LLC
   * SPDX-License-Identifier: BSD-3-Clause
   *)
*/
